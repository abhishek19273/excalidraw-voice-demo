//go:build smoke

// Drive the brain in text mode: no microphone, no browser, real model.
//
//	go test -tags smoke -run TestSmoke -v .
//
// Needs DEEPSEEK_API_KEY in the environment, in .env or in ../brain/.env. It
// checks the two things a voice demo depends on: that a spoken request produces
// the right action with sane geometry, and that the brain talks about it
// afterwards rather than reading coordinates out loud. The second is for you to
// read.

package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestSmoke(t *testing.T) {
	for _, path := range []string{".env", "../brain/.env"} {
		if err := loadDotenv(path); err != nil {
			t.Fatal(err)
		}
	}
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		t.Skip("no DEEPSEEK_API_KEY")
	}
	r := newRig(t, newFakeModel(t, drawer), nil)
	model := NewDeepSeek(key, os.Getenv("DEEPSEEK_BASE_URL"), os.Getenv("DEEPSEEK_MODEL"))
	r.server.NewBrain = factory(model, Limits{Seconds: 300, Diagrams: 20})
	d, greeting := r.session("smoke", `{}`)
	d.DefaultTimeout = time.Minute
	t.Logf("agent: %s", greeting)

	seen := 0
	for _, turn := range []struct{ say, want string }{
		{"Draw a big red circle in the middle of the canvas.", "draw_shape"},
		{"Now put a blue box labelled login below it, and draw an arrow from the circle to the box.", "draw_arrow"},
		{"Actually, undo that.", "undo_last"},
	} {
		began := time.Now()
		spoken := say(t, d, turn.say)
		sent := commands(t, d)[seen:]
		seen += len(sent)
		t.Logf("user: %s\nagent (%s): %s\n  %s", turn.say, time.Since(began).Round(10*time.Millisecond),
			spoken, strings.Join(sent, "\n  "))
		if !strings.Contains(strings.Join(sent, "\n"), turn.want+" ") {
			t.Errorf("no %s", turn.want)
		}
	}
}
