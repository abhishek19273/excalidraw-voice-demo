package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voqalize/voqalize-go/conformance"
	"github.com/voqalize/voqalize-go/voice"
)

// testdata/python_request.json is what the Python brain sends for this
// conversation: the prompt, the tools with their schemas, and the settings.
func TestRequestIsThePythonBrains(t *testing.T) {
	raw, err := os.ReadFile("testdata/python_request.json")
	if err != nil {
		t.Fatal(err)
	}
	b := NewExcalidrawBrain(NewDeepSeek("stub", "", ""), Limits{})
	p := &provider{api: NewDeepSeek("stub", "", ""), system: systemPrompt}
	call := func(id, name string) *part { return &part{kind: partCall, callID: id, name: name, arguments: "{}"} }
	result := func(id string) *turn {
		return &turn{role: roleResults, parts: []*part{{kind: partResult, callID: id, text: `{"result":"Done."}`}}}
	}
	body, err := marshal(p.body([]*turn{
		p.NewUserTurn("hi"),
		{role: roleModel, parts: []*part{{text: "Dr"}, {text: "aw"}, call("c1", "draw_shape")}},
		result("c1"),
		{role: roleModel, parts: []*part{call("c2", "undo_last")}},
		result("c2"),
	}, p.TurnRequest(b.Tools(), voice.ToolChoiceAuto)))
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for key := range want {
		if !reflect.DeepEqual(got[key], want[key]) {
			t.Errorf("%s:\n got %v\nwant %v", key, got[key], want[key])
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d fields, want %d", len(got), len(want))
	}
}

// once answers the first request with script and speaks after that.
func once(script func(out reply)) func(chatRequest, reply) {
	var asked atomic.Bool
	return func(_ chatRequest, out reply) {
		if asked.CompareAndSwap(false, true) {
			script(out)
			return
		}
		out.say("There you go.")
	}
}

func TestOmittedArgumentsTakeTheDefaults(t *testing.T) {
	for _, c := range []struct{ tool, arguments, want string }{
		{"draw_shape", `{}`, `draw_shape {"shape":"rectangle","x":100,"y":100,"width":200,"height":120,"stroke_color":"#1e1e1e","background_color":"transparent","label":""}`},
		{"draw_shape", ``, `draw_shape {"shape":"rectangle","x":100,"y":100,"width":200,"height":120,"stroke_color":"#1e1e1e","background_color":"transparent","label":""}`},
		{"draw_shape", `{"x":0,"label":"a <b> & c"}`, `draw_shape {"shape":"rectangle","x":0,"y":100,"width":200,"height":120,"stroke_color":"#1e1e1e","background_color":"transparent","label":"a <b> & c"}`},
		{"draw_arrow", `{}`, `draw_arrow {"x1":100,"y1":100,"x2":300,"y2":100,"stroke_color":"#1e1e1e","label":"","arrowhead":true}`},
		{"draw_arrow", `{"arrowhead":false}`, `draw_arrow {"x1":100,"y1":100,"x2":300,"y2":100,"stroke_color":"#1e1e1e","label":"","arrowhead":false}`},
		{"draw_text", `{"text":"hi"}`, `draw_text {"text":"hi","x":100,"y":100,"font_size":20,"stroke_color":"#1e1e1e"}`},
	} {
		t.Run(c.tool+c.arguments, func(t *testing.T) {
			r := newRig(t, newFakeModel(t, once(func(out reply) { out.call("c1", c.tool, c.arguments) })), nil)
			d, _ := r.session("s", `{}`)
			say(t, d, "go")
			if got := commands(t, d); !slices.Equal(got, []string{`quota {"diagrams_left":19}`, c.want}) {
				t.Errorf("the page got %q", got)
			}
		})
	}
}

// Arguments the tool cannot take draw nothing, spend nothing, and are answered.
func TestBadArgumentsAreAnsweredAndCostNothing(t *testing.T) {
	for _, c := range []struct{ tool, arguments string }{
		{"draw_text", `{}`},                    // text is required
		{"draw_shape", `{"shape":"triangle"}`}, // not one of the three
		{"draw_shape", `{"colour":"red"}`},     // no such field
		{"draw_shape", `{"x":1`},               // cut short by max_tokens
		{"clear_canvas", `[]`},
	} {
		t.Run(c.tool+c.arguments, func(t *testing.T) {
			model := newFakeModel(t, once(func(out reply) { out.call("c1", c.tool, c.arguments) }))
			d, _ := newRig(t, model, nil).session("s", `{}`)
			say(t, d, "go")
			if got := commands(t, d); len(got) != 0 {
				t.Errorf("the page got %q", got)
			}
			if role, said := lastSaid(model.last()); role != "tool" || !strings.HasPrefix(said, `{"error":`) {
				t.Errorf("the model read %s %q", role, said)
			}
		})
	}
}

// A tool that does not exist is answered too, but the model reads that with the
// next turn: only the tools marked NeedsResultNow ask it again at once.
func TestAnUnknownToolIsAnswered(t *testing.T) {
	model := newFakeModel(t, once(func(out reply) { out.call("c1", "draw_star", "{}") }))
	d, _ := newRig(t, model, nil).session("s", `{}`)
	if _, err := d.UserSays(t.Context(), "go", conformance.TurnOptions{Timeout: 200 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	say(t, d, "hello")
	got := dialogue(model.last())
	want := `tool: {"error":"there is no tool named 'draw_star'"}`
	if len(got) != 5 || got[3] != want {
		t.Errorf("the model was sent %q", got)
	}
}

func TestToolCallsArriveInFragmentsByIndex(t *testing.T) {
	model := newFakeModel(t, once(func(out reply) {
		piece := func(index int, rest string) {
			out.delta(fmt.Sprintf(`{"content":null,"tool_calls":[{"index":%d,%s}]}`, index, rest))
		}
		piece(0, `"id":"a","type":"function","function":{"name":"draw_text","arguments":""}`)
		piece(0, `"function":{"arguments":"{\"te"}`)
		piece(1, `"id":"b","type":"function","function":{"name":"undo_last","arguments":"{"}`)
		piece(0, `"function":{"arguments":"xt\":\"hé\"}"}`)
		piece(1, `"function":{"arguments":"}"}`)
	}))
	d, _ := newRig(t, model, nil).session("s", `{}`)
	say(t, d, "go")
	want := []string{`quota {"diagrams_left":19}`, `draw_text`, `undo_last {}`}
	got := commands(t, d)
	if len(got) != 3 || got[0] != want[0] || !strings.HasPrefix(got[1], want[1]) || got[2] != want[2] {
		t.Fatalf("the page got %q", got)
	}
	messages := model.last().Messages
	calls := messages[len(messages)-3].ToolCalls
	if len(calls) != 2 || calls[0].ID != "a" || calls[0].Function.Arguments != `{"text":"hé"}` || calls[1].ID != "b" {
		t.Errorf("the calls went back as %+v", calls)
	}
}

// dialogue is the conversation the model was sent, without the prompt.
func dialogue(req chatRequest) []string {
	var out []string
	for _, m := range req.Messages[1:] {
		line := m.Role + ":"
		if m.Content != nil {
			line += " " + *m.Content
		}
		for _, c := range m.ToolCalls {
			line += " [" + c.Function.Name + "]"
		}
		out = append(out, line)
	}
	return out
}

func bargeIn(t *testing.T, d *conformance.VoqalizeDriver, text string, opts conformance.BargeInOptions) {
	t.Helper()
	if _, err := d.BargeIn(t.Context(), text, opts); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryKeepsOnlyWhatWasHeard(t *testing.T) {
	const greeting = "assistant: Whiteboard's ready. What should I draw?"
	heard, nothing := "I drew a", ""
	for _, c := range []struct {
		name   string
		script func(req chatRequest, out reply)
		barge  conformance.BargeInOptions
		want   []string
	}{
		{
			"cut while the model still speaks",
			func(_ chatRequest, out reply) {
				out.say("I drew a circle ")
				out.say("and I could go on ")
				out.hang()
			},
			conformance.BargeInOptions{HeardPrefix: &heard},
			[]string{greeting, "user: draw", "assistant: I drew a", "user: hello"},
		},
		{
			"cut before a word was heard",
			func(_ chatRequest, out reply) { out.say("I drew a circle."); out.hang() },
			conformance.BargeInOptions{HeardPrefix: &nothing},
			[]string{greeting, "user: draw", "user: hello"},
		},
		{
			"cut in the speech after a tool",
			func(req chatRequest, out reply) {
				if role, _ := lastSaid(req); role == "tool" {
					out.say("I drew a circle for you.")
					out.hang()
					return
				}
				out.call("c1", "draw_shape", "{}")
			},
			conformance.BargeInOptions{HeardPrefix: &heard},
			[]string{greeting, "user: draw", "assistant: [draw_shape]", `tool: {"result":"Done."}`, "assistant: I drew a", "user: hello"},
		},
		{
			"cut between the tool and the speech",
			func(req chatRequest, out reply) {
				if role, _ := lastSaid(req); role == "tool" {
					out.hang()
					return
				}
				out.call("c1", "draw_shape", "{}")
			},
			conformance.BargeInOptions{NoWaitForSpeech: true, SpeakDelay: 300 * time.Millisecond},
			[]string{greeting, "user: draw", "assistant: [draw_shape]", `tool: {"result":"Done."}`, "user: hello"},
		},
		{
			"cut while a call still streams",
			func(_ chatRequest, out reply) {
				out.delta(`{"tool_calls":[{"index":0,"id":"c1","function":{"name":"draw_shape","arguments":"{\"x\":"}}]}`)
				out.hang()
			},
			conformance.BargeInOptions{NoWaitForSpeech: true, SpeakDelay: 300 * time.Millisecond},
			[]string{greeting, "user: draw", "user: hello"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			model := newFakeModel(t, func(req chatRequest, out reply) {
				if _, said := lastSaid(req); said == "hello" {
					out.say("Hello.")
					return
				}
				c.script(req, out)
			})
			d, _ := newRig(t, model, nil).session("s", `{}`)
			bargeIn(t, d, "draw", c.barge)
			if got := say(t, d, "hello"); got != "Hello." {
				t.Errorf("spoken: %q", got)
			}
			if got := dialogue(model.last()); !slices.Equal(got, c.want) {
				t.Errorf("the model was sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

// A model that fails ends the turn, not the call.
func TestAStreamThatFailsEndsOnlyItsTurn(t *testing.T) {
	model := newFakeModel(t, func(req chatRequest, out reply) {
		if _, said := lastSaid(req); said == "break" {
			fmt.Fprint(out.w, "data: {\"error\":{\"message\":\"overloaded\"}}\n\n")
			return
		}
		out.say("Hello.")
	})
	d, _ := newRig(t, model, nil).session("s", `{}`)
	if _, err := d.UserSays(t.Context(), "break", conformance.TurnOptions{Timeout: 200 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if got := say(t, d, "hello"); got != "Hello." {
		t.Errorf("spoken: %q", got)
	}
}

func TestRequestsAreRetriedBeforeTheStreamBegins(t *testing.T) {
	for _, c := range []struct {
		status, failures int
		tries            int32
		ok               bool
	}{{503, 2, 3, true}, {429, 1, 2, true}, {500, 9, 3, false}, {401, 9, 1, false}} {
		var tries atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if int(tries.Add(1)) <= c.failures {
				w.WriteHeader(c.status)
			}
		}))
		api := NewDeepSeek("stub", srv.URL, "")
		api.pause = time.Millisecond
		body, err := api.open(t.Context(), []byte("{}"))
		if err == nil {
			body.Close()
		}
		if (err == nil) != c.ok || tries.Load() != c.tries {
			t.Errorf("%d, %d times: %d tries, err %v", c.status, c.failures, tries.Load(), err)
		}
		srv.Close()
	}
}
