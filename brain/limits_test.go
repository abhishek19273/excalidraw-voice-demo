package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/voqalize/voqalize-go/conformance"
	"github.com/voqalize/voqalize-go/wire"
)

const circle = `draw_shape {"shape":"ellipse","x":100,"y":100,"width":200,"height":120,` +
	`"stroke_color":"#1e1e1e","background_color":"transparent","label":""}`

// Two diagrams allowed: draw, draw again on the same canvas, clear, draw (the
// second diagram), clear, draw (refused).
func TestDiagramsAreCountedPerCanvas(t *testing.T) {
	model, gateway := newFakeModel(t, drawer), newFakeGateway(t, 0)
	r := newRig(t, model, gateway)
	d, greeting := r.session("s1", `{"seconds":60,"diagrams":2}`)
	if greeting != "Whiteboard's ready. What should I draw?" {
		t.Errorf("greeting: %q", greeting)
	}
	var spoken []string
	for _, text := range []string{"draw a circle", "draw another", "clear it", "draw a circle", "clear it", "draw a circle"} {
		spoken = append(spoken, say(t, d, text))
	}
	want := []string{
		`quota {"diagrams_left":1}`, circle, circle, "clear_canvas {}",
		`quota {"diagrams_left":0}`, circle, "clear_canvas {}",
	}
	if got := commands(t, d); !slices.Equal(got, want) {
		t.Errorf("the page got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if spoken[5] != "Nothing drawn, sorry." || spoken[0] != "There you go." {
		t.Errorf("spoken: %q", spoken)
	}
	var results []string
	for _, m := range model.last().Messages {
		if m.Role == "tool" {
			results = append(results, *m.Content)
		}
	}
	ok := `{"result":"Done."}`
	wantResults := []string{ok, ok, ok, ok, `{"result":"` + clearedLast + `"}`, `{"result":"` + noDiagrams + `"}`}
	if !slices.Equal(results, wantResults) {
		t.Errorf("the model read %q", results)
	}

	_ = d.Close()
	eventually(t, "the end report", func() bool { _, end := gateway.of("s1"); return end != nil })
	if events, _ := gateway.of("s1"); !slices.Equal(events, []string{"start", "diagram", "diagram", "end"}) {
		t.Errorf("reported %q", events)
	}
}

// The brain hangs up with an End, and Voqalize closes the call on it.
func TestHangsUpWhenTheSecondsAreSpent(t *testing.T) {
	gateway := newFakeGateway(t, 0)
	r := newRig(t, newFakeModel(t, drawer), gateway)
	began := time.Now()
	d, _ := r.session("s2", `{"seconds":2,"diagrams":3}`)
	eventually(t, "the hang-up", func() bool {
		return slices.ContainsFunc(d.Log(), func(r conformance.Recorded) bool {
			_, end := r.Frame.(*wire.EndFrame)
			return end
		})
	})
	if took := time.Since(began); took < 1900*time.Millisecond || took > 4*time.Second {
		t.Errorf("hung up after %s", took)
	}
	if err := d.EndSession(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if code := d.CloseCode(); code != 1000 {
		t.Errorf("closed with %d", code)
	}
	// Closed only once the end was reported, so there is nothing to wait for.
	events, seconds := gateway.of("s2")
	if !slices.Equal(events, []string{"start", "end"}) || seconds == nil || *seconds != 2 {
		t.Errorf("reported %q, seconds %v", events, seconds)
	}
}

func TestNoDiagramsLeftIsSaidInTheGreeting(t *testing.T) {
	r := newRig(t, newFakeModel(t, drawer), nil)
	d, greeting := r.session("s3", `{"seconds":60,"diagrams":0}`)
	if greeting != "Today's diagrams are used up. They come back within a day." {
		t.Errorf("greeting: %q", greeting)
	}
	if got := say(t, d, "draw a circle"); got != "Nothing drawn, sorry." {
		t.Errorf("spoken: %q", got)
	}
	if got := commands(t, d); len(got) != 0 {
		t.Errorf("the page got %q", got)
	}
}

func TestAllowanceFromInit(t *testing.T) {
	for _, c := range []struct {
		init              string
		seconds, diagrams int
	}{
		{`{}`, 300, 20},
		{`null`, 300, 20},
		{`{"seconds":0,"diagrams":0}`, 0, 0},
		{`{"seconds":45,"diagrams":1}`, 45, 1},
		{`{"seconds":45.9,"diagrams":"2"}`, 45, 2},
		{`{"seconds":-5,"diagrams":null}`, 0, 20},
		{`{"seconds":"soon","diagrams":[]}`, 300, 20},
		{`{"seconds":1e300}`, maxWhole, 20},
	} {
		a := NewAllowance("s", wire.JSON(c.init), Limits{Seconds: 300, Diagrams: 20})
		if a.Seconds != c.seconds || a.Diagrams != c.diagrams {
			t.Errorf("%s: %d seconds, %d diagrams", c.init, a.Seconds, a.Diagrams)
		}
	}
}

func TestReportsAreRetriedAndOutliveTheSession(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct{ failures, tries, delivered int }{{0, 1, 1}, {2, 3, 1}, {9, 3, 0}} {
		gateway := newFakeGateway(t, c.failures)
		g := NewGateway(gateway.URL, "test-secret")
		g.pause = time.Millisecond
		NewAllowance("s", nil, Limits{Gateway: g}).Finish(cancelled)
		if gateway.tries != c.tries || len(gateway.reports) != c.delivered {
			t.Errorf("%d failures: %d tries, %d delivered", c.failures, gateway.tries, len(gateway.reports))
		}
	}
}

func TestReportBodies(t *testing.T) {
	zero := 0
	for want, report := range map[string]usage{
		`{"session_id":"s","event":"start"}`:           {SessionID: "s", Event: "start"},
		`{"session_id":"s","event":"end","seconds":0}`: {SessionID: "s", Event: "end", Seconds: &zero},
	} {
		if got, _ := json.Marshal(report); string(got) != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

// A gateway that does not answer costs the turn nothing.
func TestASlowGatewayHoldsUpNoTurn(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	r := newRig(t, newFakeModel(t, drawer), &fakeGateway{Server: slow})
	d, _ := r.session("s4", `{}`)
	began := time.Now()
	if got := say(t, d, "draw a circle"); got != "There you go." {
		t.Errorf("spoken: %q", got)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the turn took %s", took)
	}
}
