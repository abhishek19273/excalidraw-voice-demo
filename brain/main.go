// The Excalidraw voice demo's brain.
//
//	cp .env.example .env   # and fill it in
//	go run .
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/voqalize/voqalize-go"
)

// Long enough for a usage report to be tried three times.
const shutdownWait = 30 * time.Second

func main() {
	slog.SetDefault(slog.New(voqalize.NewLogHandler(os.Stderr, voqalize.LogOptions{})))
	if err := run(); err != nil {
		slog.Error("the brain stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	if err := loadDotenv(".env"); err != nil {
		return err
	}
	server, err := fromEnv()
	if err != nil {
		return err
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	// Fly.io stops a machine with SIGINT, most other hosts with SIGTERM.
	signals, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()

	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: server.Routes(), ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()
	slog.Info("listening", "addr", listener.Addr().String())

	select {
	case err := <-failed:
		return err
	case <-signals.Done():
	}
	cancel() // a second signal ends the process at once
	slog.Info("shutting down")
	ctx, stop := context.WithTimeout(context.Background(), shutdownWait)
	defer stop()
	return server.Shutdown(ctx, srv)
}

// fromEnv builds the server from the environment. What a call could not do
// without is asked for now, not when the first visitor is on the line.
func fromEnv() (*Server, error) {
	agentID, key := os.Getenv("VOQALIZE_AGENT_ID"), os.Getenv("DEEPSEEK_API_KEY")
	if agentID == "" {
		return nil, errors.New("set VOQALIZE_AGENT_ID to the agent this brain answers for")
	}
	if key == "" {
		return nil, errors.New("set DEEPSEEK_API_KEY")
	}
	seconds, err := intEnv("LIMIT_SECONDS", 300)
	if err != nil {
		return nil, err
	}
	diagrams, err := intEnv("LIMIT_DIAGRAMS", 20)
	if err != nil {
		return nil, err
	}
	limits := Limits{
		Seconds:  seconds,
		Diagrams: diagrams,
		Gateway:  NewGateway(os.Getenv("GATEWAY_URL"), os.Getenv("USAGE_SECRET")),
	}
	model := NewDeepSeek(key, os.Getenv("DEEPSEEK_BASE_URL"), os.Getenv("DEEPSEEK_MODEL"))
	return NewServer(factory(model, limits), agentID), nil
}

// factory returns what makes the brain of each session.
func factory(model *DeepSeek, limits Limits) voqalize.BrainFactory {
	return func(context.Context, voqalize.Identity) (voqalize.Brain, error) {
		return NewExcalidrawBrain(model, limits), nil
	}
}

func intEnv(name string, fallback int) (int, error) {
	text := os.Getenv(name)
	if text == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 0 || n > maxWhole {
		return 0, fmt.Errorf("%s must be a whole number, not %q", name, text)
	}
	return n, nil
}

// loadDotenv sets what a .env file names and the environment does not. No file
// is no error: a host sets the environment itself.
func loadDotenv(path string) error {
	text, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(text)) {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		name, value, ok := strings.Cut(line, "=")
		if name = strings.TrimSpace(name); !ok || strings.HasPrefix(name, "#") {
			continue
		}
		value = strings.TrimSpace(value)
		if n := len(value); n > 1 && (value[0] == '"' || value[0] == '\'') && value[n-1] == value[0] {
			value = value[1 : n-1]
		}
		if _, set := os.LookupEnv(name); !set {
			if err := os.Setenv(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}
