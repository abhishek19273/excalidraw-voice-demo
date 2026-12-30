package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/voqalize/voqalize-go"
	"github.com/voqalize/voqalize-go/conformance"
)

// The SDK's own suite, against the route Voqalize dials.
func TestConformance(t *testing.T) {
	r := newRig(t, newFakeModel(t, drawer), nil)
	conformance.Run(t, r.voiceURL(), conformance.SuiteOptions{PrivateKeyPEM: r.keys.PrivatePEM, AgentID: testAgent})
}

func TestHealthz(t *testing.T) {
	r := newRig(t, newFakeModel(t, drawer), nil)
	for method, want := range map[string]string{"GET": `{"ok":true}`, "HEAD": ""} {
		req, _ := http.NewRequestWithContext(t.Context(), method, r.http.URL+"/healthz", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || string(body) != want || res.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: %s %q", method, res.Status, body)
		}
	}
}

func TestVoiceRefusesStrangers(t *testing.T) {
	gateway := newFakeGateway(t, 0)
	r := newRig(t, newFakeModel(t, drawer), gateway)
	d := r.dial("s1", "agent_of_someone_else")
	eventually(t, "the refusal", func() bool { return d.CloseCode() != 0 })
	if code := d.CloseCode(); code != 4000 {
		t.Errorf("another agent's token: closed with %d", code)
	}
	res, err := http.Get(r.http.URL + "/voice")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("no session_id: %s", res.Status)
	}
	if gateway.tries != 0 {
		t.Error("a refused session was reported")
	}
}

// Stopping the process ends the calls, and waits for what they still report.
func TestShutdownReportsTheCallsItEnds(t *testing.T) {
	gateway := newFakeGateway(t, 0)
	r := newRig(t, newFakeModel(t, drawer), gateway)
	d, _ := r.session("s1", `{}`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := r.server.Shutdown(ctx, r.http.Config); err != nil {
		t.Fatal(err)
	}
	if events, _ := gateway.of("s1"); !slices.Equal(events, []string{"start", "end"}) {
		t.Errorf("reported %q", events)
	}
	eventually(t, "the close", func() bool { return d.CloseCode() != 0 })
	if code := d.CloseCode(); code != 1012 {
		t.Errorf("closed with %d", code)
	}
}

func TestDotenvYieldsToTheEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	text := "# a comment\nBRAIN_TEST_A=one\nexport BRAIN_TEST_B=\"two words\"\n\nBRAIN_TEST_C=file\nBRAIN_TEST_D=\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRAIN_TEST_C", "environment")
	for _, name := range []string{"BRAIN_TEST_A", "BRAIN_TEST_B", "BRAIN_TEST_D"} {
		t.Cleanup(func() { os.Unsetenv(name) })
	}
	if err := loadDotenv(path); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"BRAIN_TEST_A": "one", "BRAIN_TEST_B": "two words", "BRAIN_TEST_C": "environment", "BRAIN_TEST_D": "",
	} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	if err := loadDotenv(filepath.Join(t.TempDir(), "none")); err != nil {
		t.Error(err)
	}
}

func TestSettingsFromTheEnvironment(t *testing.T) {
	for _, name := range []string{"VOQALIZE_AGENT_ID", "DEEPSEEK_API_KEY", "LIMIT_SECONDS", "LIMIT_DIAGRAMS", "GATEWAY_URL"} {
		t.Setenv(name, "")
	}
	if _, err := fromEnv(); err == nil {
		t.Error("started without an agent id")
	}
	t.Setenv("VOQALIZE_AGENT_ID", testAgent)
	if _, err := fromEnv(); err == nil {
		t.Error("started without a model key")
	}
	t.Setenv("DEEPSEEK_API_KEY", "stub")
	limitsOf := func() Limits {
		t.Helper()
		s, err := fromEnv()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := s.NewBrain(t.Context(), voqalize.Identity{})
		return b.(*ExcalidrawBrain).limits
	}
	if got := limitsOf(); got != (Limits{Seconds: 300, Diagrams: 20}) {
		t.Errorf("defaults: %+v", got)
	}
	t.Setenv("LIMIT_SECONDS", "60")
	t.Setenv("LIMIT_DIAGRAMS", "0")
	if got := limitsOf(); got != (Limits{Seconds: 60}) {
		t.Errorf("set: %+v", got)
	}
	t.Setenv("LIMIT_DIAGRAMS", "many")
	if _, err := fromEnv(); err == nil {
		t.Error("started with a limit that is no number")
	}
}
