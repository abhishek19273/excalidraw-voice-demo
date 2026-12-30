// The allowance one session runs under, and the reports that keep the ledger.
//
// The gateway (web/functions) decides what a visitor has left today and passes
// it to the brain as the session's init, which only a holder of the agent's
// secret key can set. The brain enforces it for the length of the call and
// reports what was spent back to the gateway, which is the only place usage is
// stored.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/voqalize/voqalize-go/wire"
)

// Limits is what a session gets when nobody set an allowance (a local run, or
// the console Playground), and where usage is reported. The defaults are a
// visitor's whole day, so no path is more generous.
type Limits struct {
	Seconds  int
	Diagrams int
	// Gateway is nil when there is no ledger to report to.
	Gateway *Gateway
}

// maxWhole keeps a silly allowance inside what a time.Duration can hold.
const maxWhole = math.MaxInt32

// whole reads a count as leniently as Python's int(): a number is cut to a whole
// one, digits in a string count, a negative is 0. Anything else is fallback.
func whole(raw json.RawMessage, fallback int) int {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return fallback
	}
	var n float64
	switch v := v.(type) {
	case float64:
		n = v
	case bool:
		if v {
			n = 1
		}
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return fallback
		}
		n = float64(i)
	default:
		return fallback
	}
	return int(min(max(n, 0), maxWhole))
}

// Allowance is one session's budget: seconds on the line and diagrams started.
// Its user guards the counts; the reports run on goroutines of their own.
type Allowance struct {
	SessionID string
	Seconds   int
	Diagrams  int

	used    int
	started time.Time
	gateway *Gateway
	pending sync.WaitGroup
}

// NewAllowance reads the budget from the session's init. A key that is missing
// takes the default; an explicit 0 stays 0.
func NewAllowance(sessionID string, init wire.JSON, limits Limits) *Allowance {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(init, &fields) // not an object: no fields, so the defaults
	return &Allowance{
		SessionID: sessionID,
		Seconds:   whole(fields["seconds"], limits.Seconds),
		Diagrams:  whole(fields["diagrams"], limits.Diagrams),
		started:   time.Now(),
		gateway:   limits.Gateway,
	}
}

// DiagramsLeft is how many more diagrams may be started.
func (a *Allowance) DiagramsLeft() int { return max(0, a.Diagrams-a.used) }

// Elapsed is the whole seconds used, never more than were given.
func (a *Allowance) Elapsed() int {
	return min(a.Seconds, int(math.RoundToEven(time.Since(a.started).Seconds())))
}

// StartDiagram spends one diagram. False, and nothing spent, when none are left.
func (a *Allowance) StartDiagram(ctx context.Context) bool {
	if a.DiagramsLeft() == 0 {
		return false
	}
	a.used++
	a.Report(ctx, "diagram")
	return true
}

// Report tells the gateway, without making anyone wait for it.
func (a *Allowance) Report(ctx context.Context, event string) {
	a.pending.Go(func() {
		a.gateway.Send(ctx, usage{SessionID: a.SessionID, Event: event})
	})
}

// Finish reports the end of the session and returns once that is delivered or
// given up on. It lets the reports under way go first: the gateway does not
// count a diagram it hears of after the end.
func (a *Allowance) Finish(ctx context.Context) {
	seconds := a.Elapsed()
	a.pending.Wait()
	a.gateway.Send(ctx, usage{SessionID: a.SessionID, Event: "end", Seconds: &seconds})
}

// ─── The gateway ────────────────────────────────────────────────────────────

// usage is one report, as web/functions/api/usage.ts reads it.
type usage struct {
	SessionID string `json:"session_id"`
	Event     string `json:"event"`
	Seconds   *int   `json:"seconds,omitempty"`
}

const reportTries = 3

// Gateway is where usage is reported.
type Gateway struct {
	url    string
	secret string
	client *http.Client
	// pause is the wait after the first failed try; the second waits twice it.
	pause time.Duration
}

// NewGateway returns the gateway at url, or nil when there is none.
func NewGateway(url, secret string) *Gateway {
	if url == "" {
		return nil
	}
	return &Gateway{
		url:    strings.TrimRight(url, "/") + "/api/usage",
		secret: secret,
		client: &http.Client{
			Timeout: 8 * time.Second,
			// A redirect would turn the POST into a GET: count it as a failure.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		pause: time.Second,
	}
}

// Send delivers one report, trying three times. It outlives ctx, which is
// cancelled when the turn is cut or the session ends; what is spent is spent.
func (g *Gateway) Send(ctx context.Context, report usage) {
	if g == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for try := 1; try <= reportTries; try++ {
		err := g.post(ctx, report)
		if err == nil {
			return
		}
		slog.WarnContext(ctx, "usage report failed", "event", report.Event, "try", try, "err", err)
		if try < reportTries {
			time.Sleep(time.Duration(try) * g.pause)
		}
	}
}

func (g *Gateway) post(ctx context.Context, report usage) error {
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.secret)
	res, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10)) // so the connection is reused
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("the gateway answered %s", res.Status)
	}
	return nil
}
