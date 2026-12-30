// The brain: turns spoken drawing requests into Excalidraw elements.
//
// Every tool below dispatches an action of the same shape. The browser receives
// it as an RTVI `ui-command` and hands the payload to Excalidraw's element
// skeleton API, so the field names here are deliberately the ones Excalidraw
// already knows. The page reads them in web/src/drawing.ts.

package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/voqalize/voqalize-go"
	"github.com/voqalize/voqalize-go/voice"
)

// The visible canvas the model is told it is drawing on, in Excalidraw's own
// coordinates: origin top-left, y grows downward. The page scrolls to fit after
// every change, so being off by a little is harmless.
const canvasW, canvasH = 1200, 700

var systemPrompt = fmt.Sprintf(`You draw on an Excalidraw whiteboard for a user who is speaking to you.

The canvas is %d wide and %d tall. The origin is the top-left
corner and y grows downward, so the middle of the canvas is about
x=%d, y=%d. The x and y you pass are the TOP-LEFT of
the shape, not its centre, so subtract half the width and half the height to
centre something.

Draw first, talk after. When a request is clear enough to draw, call the tools
and then say one short sentence about what you drew. Never read coordinates or
hex codes out loud, and never ask which shade of red they meant.

Place things so they do not overlap unless the user asked them to. Keep a rough
memory of where you have already put things and leave about 60 units of space
between them. For a flow or a diagram, lay the boxes out left to right and join
them with arrows.

Colors may be plain CSS names like "red" or "cornflowerblue". Use
background_color to fill a shape; the default is no fill at all. A label is
drawn in black inside the shape, so when a shape has a label, fill it with a
pale color like "lightblue" and put the strong color on the stroke instead.

This is a public demo with a daily allowance: a few diagrams and a few minutes
of talking per visitor. A diagram is one canvas, from the first thing drawn on
it until it is cleared. Say only what a tool result says happened. When a
result starts with NOT DONE, nothing was drawn: tell the user in one sentence
that today's diagrams are used up and that the allowance resets within a day,
and do not try again.

You are a whiteboard, not a chatbot. If the user just chats, reply in one line.`,
	canvasW, canvasH, canvasW/2, canvasH/2)

const (
	done       = "Done."
	noDiagrams = "NOT DONE: today's diagram allowance is used up, so nothing was drawn. " +
		"It resets within 24 hours."
	clearedLast = "Done. The canvas is clear, but no diagrams are left today, so nothing more can be drawn."
)

// ─── Actions ────────────────────────────────────────────────────────────────

// The three drawing actions are also the arguments of their tools. The default
// tags fill a field the model left out; without them it would be a Go zero.
// ActionName pins the name on the wire, and makes the SDK refuse unknown keys.

// Shape is the kind of a DrawShape.
type Shape string

func (Shape) JSONSchemaEnum() []any { return []any{"rectangle", "ellipse", "diamond"} }

// DrawShape is a closed shape on the canvas.
type DrawShape struct {
	Shape           Shape  `json:"shape" default:"rectangle"`
	X               int    `json:"x" default:"100"`
	Y               int    `json:"y" default:"100"`
	Width           int    `json:"width" default:"200"`
	Height          int    `json:"height" default:"120"`
	StrokeColor     string `json:"stroke_color" default:"#1e1e1e"`
	BackgroundColor string `json:"background_color" default:"transparent"`
	Label           string `json:"label" default:""`
}

func (DrawShape) ActionName() string            { return "draw_shape" }
func (DrawShape) JSONSchemaDescription() string { return "A closed shape on the canvas." }

// DrawArrow is a straight arrow or line between two points.
type DrawArrow struct {
	X1          int    `json:"x1" default:"100"`
	Y1          int    `json:"y1" default:"100"`
	X2          int    `json:"x2" default:"300"`
	Y2          int    `json:"y2" default:"100"`
	StrokeColor string `json:"stroke_color" default:"#1e1e1e"`
	Label       string `json:"label" default:""`
	Arrowhead   bool   `json:"arrowhead" default:"true"`
}

func (DrawArrow) ActionName() string { return "draw_arrow" }
func (DrawArrow) JSONSchemaDescription() string {
	return "A straight arrow or line between two points."
}

// DrawText is a standalone line of text.
type DrawText struct {
	Text        string `json:"text"`
	X           int    `json:"x" default:"100"`
	Y           int    `json:"y" default:"100"`
	FontSize    int    `json:"font_size" default:"20"`
	StrokeColor string `json:"stroke_color" default:"#1e1e1e"`
}

func (DrawText) ActionName() string            { return "draw_text" }
func (DrawText) JSONSchemaDescription() string { return "A standalone line of text." }

// ClearCanvas wipes the canvas.
type ClearCanvas struct{}

func (ClearCanvas) ActionName() string { return "clear_canvas" }

// UndoLast removes the most recently drawn element.
type UndoLast struct{}

func (UndoLast) ActionName() string { return "undo_last" }

// Quota is what the visitor has left, for the page to show.
type Quota struct {
	DiagramsLeft int `json:"diagrams_left"`
}

func (Quota) ActionName() string { return "quota" }

// ─── The brain ──────────────────────────────────────────────────────────────

// ExcalidrawBrain serves one session.
type ExcalidrawBrain struct {
	*DeepSeekBrain
	limits Limits

	// Two turns can overlap for a moment, so what they share is guarded. A tool
	// holds the lock from its allowance check to its last dispatch.
	mu        sync.Mutex
	allowance *Allowance
	// Whether the canvas holds a diagram already paid for. The first element
	// on a blank canvas starts a diagram; clearing it ends that diagram.
	canvasInUse bool
	deadline    *time.Timer
}

// NewExcalidrawBrain returns a fresh brain for one session.
func NewExcalidrawBrain(model *DeepSeek, limits Limits) *ExcalidrawBrain {
	b := &ExcalidrawBrain{limits: limits}
	b.DeepSeekBrain = NewDeepSeekBrain(model, systemPrompt, b.tools())
	return b
}

// ─── The allowance ──────────────────────────────────────────────────────────

func (b *ExcalidrawBrain) OnSessionStart(ctx context.Context, s *voqalize.Session) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.allowance = NewAllowance(s.ID(), s.Init(), b.limits)
	b.allowance.Report(ctx, "start")
	b.deadline = time.AfterFunc(time.Duration(b.allowance.Seconds)*time.Second, func() {
		s.End("allowance_spent")
	})
	return nil
}

func (b *ExcalidrawBrain) OnSessionEnd(ctx context.Context, s *voqalize.Session) error {
	b.mu.Lock()
	allowance, deadline := b.allowance, b.deadline
	b.mu.Unlock()
	if deadline != nil {
		deadline.Stop()
	}
	if allowance != nil {
		// Waited for: the process may be idle the moment this returns.
		allowance.Finish(ctx)
	}
	return nil
}

// draw sends one element, if it has a diagram to belong to.
func (b *ExcalidrawBrain) draw(ctx context.Context, s *voqalize.Session, element voqalize.Action) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err // the user cut this turn: spend nothing, draw nothing
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.canvasInUse {
		if !b.allowance.StartDiagram(ctx) {
			return noDiagrams, nil
		}
		b.canvasInUse = true
		if err := s.Dispatch(Quota{DiagramsLeft: b.allowance.DiagramsLeft()}); err != nil {
			return "", err
		}
	}
	return done, s.Dispatch(element)
}

// ─── The opening line ───────────────────────────────────────────────────────

func (b *ExcalidrawBrain) Greet(ctx context.Context, s *voqalize.Session) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.allowance != nil && b.allowance.DiagramsLeft() == 0 {
		return "Today's diagrams are used up. They come back within a day.", nil
	}
	return "Whiteboard's ready. What should I draw?", nil
}

// ─── Tools ──────────────────────────────────────────────────────────────────

// Every tool is marked NeedsResultNow: the model draws first and speaks once it
// has read the result, so it never announces a shape that the allowance refused.
func (b *ExcalidrawBrain) tools() []voice.Tool {
	return []voice.Tool{
		voice.NeedsResultNow(voice.NewTool("draw_shape",
			"Draw a rectangle, ellipse or diamond, optionally with a label inside it.",
			func(ctx context.Context, s *voqalize.Session, args DrawShape) (string, error) {
				return b.draw(ctx, s, args)
			})),
		voice.NeedsResultNow(voice.NewTool("draw_arrow",
			"Draw an arrow or plain line from one point to another.",
			func(ctx context.Context, s *voqalize.Session, args DrawArrow) (string, error) {
				return b.draw(ctx, s, args)
			})),
		voice.NeedsResultNow(voice.NewTool("draw_text",
			"Write a line of text on the canvas, on its own rather than inside a shape.",
			func(ctx context.Context, s *voqalize.Session, args DrawText) (string, error) {
				return b.draw(ctx, s, args)
			})),
		voice.NeedsResultNow(voice.NewTool("clear_canvas",
			"Erase everything on the canvas. Only when the user clearly asks for a blank slate.",
			b.clearCanvas)),
		voice.NeedsResultNow(voice.NewTool("undo_last",
			"Remove the single most recent element, for 'undo that' or 'take that back'.",
			b.undoLast)),
	}
}

func (b *ExcalidrawBrain) clearCanvas(ctx context.Context, s *voqalize.Session, _ struct{}) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.Dispatch(ClearCanvas{}); err != nil {
		return "", err
	}
	b.canvasInUse = false
	if b.allowance.DiagramsLeft() == 0 {
		return clearedLast, nil
	}
	return done, nil
}

func (b *ExcalidrawBrain) undoLast(ctx context.Context, s *voqalize.Session, _ struct{}) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return done, s.Dispatch(UndoLast{})
}
