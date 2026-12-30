// The brain as a web service: one WebSocket route that Voqalize dials.
//
// `/healthz` is what the host's health check and the gateway's wake-up call hit;
// on a host that sleeps when idle, the gateway waits for it before it starts a
// session, so the brain is awake by the time Voqalize dials `/voice`.

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/voqalize/voqalize-go"
)

const (
	closeRejected websocket.StatusCode = 4000 // the token did not verify, or names another agent

	// A quiet call sends nothing for minutes. Pings keep the proxies in front of
	// the brain from taking it for a dead one, and find the ones that are dead.
	pingEvery = 20 * time.Second

	maxMessage = 16 << 20
)

// Server answers for one agent. It owns its sockets, rather than leaving them
// to voqalize.Handler, for the pings and for the codes it closes with: 1012 when
// the process is stopping and 1011 when the brain failed, where Handler says 1000.
type Server struct {
	NewBrain voqalize.BrainFactory
	AgentID  string
	// PublicKeys verify the token; nil means Voqalize's own.
	PublicKeys []string

	stopping context.Context
	stop     context.CancelFunc
	calls    sync.WaitGroup
}

// NewServer returns a server for the agent.
func NewServer(newBrain voqalize.BrainFactory, agentID string) *Server {
	s := &Server{NewBrain: newBrain, AgentID: agentID}
	s.stopping, s.stop = context.WithCancel(context.Background())
	return s
}

// Routes returns the two routes.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { // HEAD too
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("GET /voice", s.voice)
	return mux
}

// Shutdown ends the calls in progress and stops srv. It returns when every
// session has sent its last usage report, or when ctx ends.
func (s *Server) Shutdown(ctx context.Context, srv *http.Server) error {
	s.stop()
	if err := srv.Shutdown(ctx); err != nil {
		return err
	}
	ended := make(chan struct{})
	go func() {
		s.calls.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) voice(w http.ResponseWriter, r *http.Request) {
	s.calls.Add(1)
	defer s.calls.Done()

	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		http.Error(w, "expected ?session_id=", http.StatusForbidden)
		return
	}
	// Any Origin: the caller is Voqalize's server, and the token is what it proves
	// itself with.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return // Accept has answered
	}
	conn.SetReadLimit(maxMessage)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.stopping, cancel)()

	ch := newChannel(conn)
	go ch.keepAlive(ctx)
	err = voqalize.RunSession(ctx, ch, s.NewBrain, voqalize.RunOptions{
		SessionID:   sessionID,
		Token:       r.Header.Get("Authorization"),
		ExpectAgent: []string{s.AgentID},
		PublicKeys:  s.PublicKeys,
	})
	close(ch.done)

	switch {
	case errors.Is(err, voqalize.ErrSessionRejected):
		_ = conn.Close(closeRejected, "unauthorized")
	case s.stopping.Err() != nil:
		_ = conn.Close(websocket.StatusServiceRestart, "")
	case err != nil:
		slog.ErrorContext(ctx, "session failed", "session_id", sessionID, "err", err)
		_ = conn.Close(websocket.StatusInternalError, "")
	default:
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
}

// ─── The socket ─────────────────────────────────────────────────────────────

// channel adapts a WebSocket to the SDK's Channel. It reads on a goroutine of
// its own: the library drops a connection whose read is cancelled, and then no
// close code could be sent on it.
type channel struct {
	conn *websocket.Conn
	in   chan []byte
	lost chan struct{} // closed once the socket can be read no more
	done chan struct{} // closed once the session is over
}

func newChannel(conn *websocket.Conn) *channel {
	c := &channel{conn: conn, in: make(chan []byte), lost: make(chan struct{}), done: make(chan struct{})}
	go c.read()
	return c
}

func (c *channel) read() {
	defer close(c.lost)
	for {
		kind, data, err := c.conn.Read(context.Background())
		if err != nil {
			return
		}
		if kind != websocket.MessageBinary {
			continue // the wire is binary
		}
		select {
		case c.in <- data:
		case <-c.done:
			return
		}
	}
}

func (c *channel) Send(ctx context.Context, data []byte) error {
	return c.conn.Write(ctx, websocket.MessageBinary, data)
}

func (c *channel) Recv(ctx context.Context) ([]byte, error) {
	select {
	case data := <-c.in:
		return data, nil
	case <-c.lost:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *channel) keepAlive(ctx context.Context) {
	tick := time.NewTicker(pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
		ping, cancel := context.WithTimeout(ctx, pingEvery)
		err := c.conn.Ping(ping)
		cancel()
		if err != nil && ctx.Err() == nil {
			_ = c.conn.CloseNow() // nobody is there: this ends the session
			return
		}
	}
}
