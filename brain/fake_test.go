// The stand-ins the tests share: one plays DeepSeek, one plays the gateway, and
// the SDK's driver plays Voqalize over a real socket to the real route. No model
// key, no microphone and no network.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/voqalize/voqalize-go/conformance"
	"github.com/voqalize/voqalize-go/wire"
)

const testAgent = "agent_test"

// fakeModel answers each request with script, which writes the stream's deltas.
type fakeModel struct {
	*httptest.Server
	mu       sync.Mutex
	requests []chatRequest
}

type reply struct {
	t *testing.T
	w http.ResponseWriter
	r *http.Request
}

// delta sends one chunk, a JSON object written as text.
func (r reply) delta(delta string) {
	fmt.Fprintf(r.w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", delta)
	r.w.(http.Flusher).Flush()
}

func (r reply) say(text string) { r.delta(fmt.Sprintf(`{"content":%q}`, text)) }

func (r reply) call(id, name, arguments string) {
	r.delta(fmt.Sprintf(`{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]}`,
		id, name, arguments))
}

// hang holds the stream open until the brain gives up on it.
func (r reply) hang() { <-r.r.Context().Done() }

func newFakeModel(t *testing.T, script func(req chatRequest, out reply)) *fakeModel {
	f := &fakeModel{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("the request is not JSON: %v", err)
		}
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer stub" {
			t.Errorf("request to %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		if err := paired(req.Messages); err != nil {
			t.Errorf("DeepSeek would refuse this request: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		script(req, reply{t, w, r})
		if r.Context().Err() == nil {
			fmt.Fprint(w, ": keep-alive\n\n",
				"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n",
				"data: [DONE]\n\n")
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// paired checks what the API insists on: the calls of an assistant message are
// answered, all of them and at once, by the tool messages after it.
func paired(messages []chatMessage) error {
	var open []string
	for i, m := range messages {
		if m.Role == "tool" {
			if len(open) == 0 || open[0] != m.ToolCallID {
				return fmt.Errorf("message %d answers %q, open calls are %v", i, m.ToolCallID, open)
			}
			open = open[1:]
			continue
		}
		if len(open) > 0 {
			return fmt.Errorf("message %d (%s) comes before the results of %v", i, m.Role, open)
		}
		for _, c := range m.ToolCalls {
			open = append(open, c.ID)
		}
	}
	if len(open) > 0 {
		return fmt.Errorf("no result for %v", open)
	}
	return nil
}

func (f *fakeModel) last() chatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1]
}

func (f *fakeModel) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// lastSaid is the newest message, in lower case.
func lastSaid(req chatRequest) (role, text string) {
	m := req.Messages[len(req.Messages)-1]
	if m.Content != nil {
		text = strings.ToLower(*m.Content)
	}
	return m.Role, text
}

// drawer calls a tool when the user says "draw" or "clear", and speaks after.
func drawer(req chatRequest, out reply) {
	role, said := lastSaid(req)
	switch {
	case role == "tool" && strings.Contains(said, "not done"):
		out.say("Nothing drawn, sorry.")
	case role == "tool":
		out.say("There you go.")
	case strings.Contains(said, "draw"):
		out.call("c1", "draw_shape", `{"shape":"ellipse"}`)
	case strings.Contains(said, "clear"):
		out.call("c2", "clear_canvas", "{}")
	default:
		out.say("Hello.")
	}
}

// fakeGateway keeps the reports it accepts. It refuses the first `failures`.
type fakeGateway struct {
	*httptest.Server
	mu       sync.Mutex
	failures int
	tries    int
	reports  []usage
}

func newFakeGateway(t *testing.T, failures int) *fakeGateway {
	g := &fakeGateway{failures: failures}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/usage" || r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Errorf("report: %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var report usage
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Errorf("the report is not JSON: %v", err)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.tries++; g.tries <= g.failures {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		g.reports = append(g.reports, report)
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *fakeGateway) of(sessionID string) (events []string, seconds *int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.reports {
		if r.SessionID == sessionID {
			events = append(events, r.Event)
			if r.Event == "end" {
				seconds = r.Seconds
			}
		}
	}
	return events, seconds
}

// rig is the brain's own server with stand-ins on both sides.
type rig struct {
	t      *testing.T
	server *Server
	http   *httptest.Server
	keys   conformance.Keypair
}

func newRig(t *testing.T, model *fakeModel, gateway *fakeGateway) *rig {
	t.Helper()
	keys, err := conformance.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	limits := Limits{Seconds: 300, Diagrams: 20}
	if gateway != nil {
		limits.Gateway = NewGateway(gateway.URL+"/", "test-secret")
		limits.Gateway.pause = time.Millisecond
	}
	api := NewDeepSeek("stub", model.URL, "")
	api.pause = time.Millisecond
	s := NewServer(factory(api, limits), testAgent)
	s.PublicKeys = []string{string(keys.PublicPEM)}
	h := httptest.NewServer(s.Routes())
	t.Cleanup(h.Close)
	t.Cleanup(s.stop)
	return &rig{t, s, h, keys}
}

func (r *rig) voiceURL() string { return "ws" + strings.TrimPrefix(r.http.URL, "http") + "/voice" }

// dial opens a session's socket with a token for agent, and starts nothing.
func (r *rig) dial(sessionID, agent string) *conformance.VoqalizeDriver {
	r.t.Helper()
	token, err := conformance.MintVoqalizeToken(r.keys.PrivatePEM, sessionID, agent, time.Hour)
	if err != nil {
		r.t.Fatal(err)
	}
	d := conformance.NewVoqalizeDriver(conformance.NewDirectConnection(r.voiceURL(), sessionID, token), sessionID)
	d.DefaultTimeout = 10 * time.Second
	d.QuietFor = 80 * time.Millisecond
	if err := d.Open(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = d.Close() })
	return d
}

// session starts a session and returns its greeting.
func (r *rig) session(sessionID, init string) (*conformance.VoqalizeDriver, string) {
	r.t.Helper()
	d := r.dial(sessionID, testAgent)
	greeting, err := d.StartSession(r.t.Context(), conformance.StartOptions{Init: wire.JSON(init)})
	if err != nil {
		r.t.Fatal(err)
	}
	if greeting == nil {
		return d, ""
	}
	return d, greeting.Text()
}

func say(t *testing.T, d *conformance.VoqalizeDriver, text string) string {
	t.Helper()
	turn, err := d.UserSays(t.Context(), text, conformance.TurnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !turn.Completed {
		t.Fatalf("no answer to %q", text)
	}
	return turn.Text()
}

// commands is what the page was sent, one "name payload" each.
func commands(t *testing.T, d *conformance.VoqalizeDriver) []string {
	t.Helper()
	var out []string
	for _, raw := range d.UICommands() {
		var c struct {
			Command string
			Payload json.RawMessage
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c.Command+" "+strings.ReplaceAll(strings.ReplaceAll(string(c.Payload), ": ", ":"), ", ", ","))
	}
	return out
}

// eventually waits for what another goroutine is about to do.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
