// A DeepSeek-backed brain: the SDK's voice core over DeepSeek's chat completions.
//
// DeepSeek speaks the OpenAI chat-completions dialect, not the Responses API the
// SDK's own openai package uses, so this is the thin layer in between: the
// context as chat messages, tools as JSON schema, and the streamed deltas read
// back. Everything else (speech first, the tool loop, history cut to what was
// heard) is the voice core's.

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/voqalize/voqalize-go"
	"github.com/voqalize/voqalize-go/voice"
)

const (
	deepSeekBaseURL = "https://api.deepseek.com"
	deepSeekModel   = "deepseek-chat"

	temperature = 0.3
	// A ceiling on every reply: a voice turn has no use for an essay, and this is
	// the last line of defence on what one turn can cost.
	maxTokens = 700

	// How often a request that failed before its stream began is made again, and
	// the first wait: what the OpenAI client for Python does by default.
	modelRetries    = 2
	modelRetryPause = 500 * time.Millisecond
	maxRetryAfter   = 2 * time.Minute
)

// DeepSeek is the model API. One serves the whole process, so sessions share
// its connections.
type DeepSeek struct {
	url    string
	key    string
	model  string
	client *http.Client
	pause  time.Duration
}

// NewDeepSeek returns a client. An empty baseURL or model is the default one.
func NewDeepSeek(key, baseURL, model string) *DeepSeek {
	if baseURL == "" {
		baseURL = deepSeekBaseURL
	}
	if model == "" {
		model = deepSeekModel
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.MaxIdleConnsPerHost = 16
	return &DeepSeek{
		url:   strings.TrimRight(baseURL, "/") + "/chat/completions",
		key:   key,
		model: model,
		// No timeout on the client: it would cut a stream. The turn's context ends
		// a request the user has stopped waiting for.
		client: &http.Client{Transport: transport},
		pause:  modelRetryPause,
	}
}

// DeepSeekBrain is the voice core with DeepSeek behind it.
type DeepSeekBrain struct {
	*voice.VoiceCore[*turn, *request]
}

// NewDeepSeekBrain returns a brain with its own, empty conversation.
func NewDeepSeekBrain(model *DeepSeek, system string, tools []voice.Tool) *DeepSeekBrain {
	p := &provider{api: model, system: system}
	p.core = voice.New(p, voice.Options{
		Model:        model.model,
		ProviderName: "deepseek",
		Tools:        func() []voice.Tool { return tools },
	})
	return &DeepSeekBrain{p.core}
}

// ─── The context ────────────────────────────────────────────────────────────

type role int

const (
	roleUser    role = iota // the user's words, and notes about them
	roleModel               // what the model wrote
	roleResults             // what its tools returned
)

type partKind int

const (
	partText partKind = iota
	partCall
	partResult
)

// turn is one turn of the conversation. The voice core finds turns and parts
// again by identity, so both are always held by pointer.
type turn struct {
	role  role
	parts []*part
}

type part struct {
	kind      partKind
	text      string // partText: the words; partResult: the result as JSON text
	callID    string // partCall, partResult
	name      string // partCall
	arguments string // partCall: the model's JSON text
}

// text is the turn's words, joined.
func (t *turn) text() string {
	var b strings.Builder
	for _, p := range t.parts {
		if p.kind == partText {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// request is one turn's settings: the tools declared, and which may be called.
type request struct {
	tools  []voice.Tool
	choice voice.ToolChoice
}

// provider answers the voice core's questions about the types above.
type provider struct {
	api    *DeepSeek
	system string
	core   *voice.VoiceCore[*turn, *request]
}

var _ voice.Provider[*turn, *request] = (*provider)(nil)

func (p *provider) NewUserTurn(text string) *turn {
	return &turn{role: roleUser, parts: []*part{{kind: partText, text: text}}}
}

func (p *provider) NewModelTurn(parts []any) *turn {
	t := &turn{role: roleModel}
	p.SetTurnParts(t, parts)
	return t
}

func (p *provider) NewResultsTurn() *turn { return &turn{role: roleResults} }
func (p *provider) RetryNoteTurn() *turn  { return p.NewUserTurn(voice.RetryText) }

func (p *provider) TurnParts(t *turn) []any {
	out := make([]any, len(t.parts))
	for i, x := range t.parts {
		out[i] = x
	}
	return out
}

func (p *provider) SetTurnParts(t *turn, parts []any) {
	t.parts = make([]*part, len(parts))
	for i, x := range parts {
		t.parts[i] = x.(*part)
	}
}

func (p *provider) NewTextPart(text string) any { return &part{kind: partText, text: text} }

func (p *provider) PartText(x any) string {
	if pt := x.(*part); pt.kind == partText {
		return pt.text
	}
	return ""
}

func (p *provider) SetPartText(x any, text string) { x.(*part).text = text }
func (p *provider) PartIsThought(any) bool         { return false }
func (p *provider) PartIsCall(x any) bool          { return x.(*part).kind == partCall }

// ─── Tools ──────────────────────────────────────────────────────────────────

func (p *provider) TurnRequest(tools []voice.Tool, choice voice.ToolChoice) *request {
	return &request{tools: tools, choice: choice}
}

func (p *provider) AnswerNowRequest(r *request) *request {
	return &request{tools: r.tools, choice: voice.ToolChoiceNone}
}

func (p *provider) RequestTools(r *request) map[string]voice.Tool {
	out := make(map[string]voice.Tool, len(r.tools))
	for _, t := range r.tools {
		out[t.Name] = t
	}
	return out
}

func (p *provider) CallName(call any) string { return call.(*part).name }

// Run runs one call and returns its result as the part that answers it.
func (p *provider) Run(ctx context.Context, s *voqalize.Session, tool *voice.Tool, call any) any {
	c := call.(*part)
	response := p.core.InvokeTool(ctx, tool, c.name, func() (any, error) {
		// Checked here for every tool: one that takes no arguments reads none.
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.arguments), &object); err != nil || object == nil {
			return nil, fmt.Errorf("arguments must be a JSON object, got %q", c.arguments)
		}
		return tool.Call(ctx, s, json.RawMessage(c.arguments))
	})
	text, err := marshal(response)
	if err != nil {
		text = []byte(`{"error":"the result could not be written as JSON"}`)
	}
	return &part{kind: partResult, callID: c.callID, text: string(text)}
}

// marshal is json.Marshal without the escapes meant for HTML pages, which would
// only cost tokens.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// ─── The request ────────────────────────────────────────────────────────────

type chatRequest struct {
	Model         string        `json:"model"`
	Messages      []chatMessage `json:"messages"`
	Stream        bool          `json:"stream"`
	StreamOptions streamOptions `json:"stream_options"`
	Temperature   float64       `json:"temperature"`
	MaxTokens     int           `json:"max_tokens"`
	Tools         []chatTool    `json:"tools,omitempty"`
	ToolChoice    any           `json:"tool_choice,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatMessage struct {
	Role string `json:"role"`
	// Content is null for an assistant message that only calls tools.
	Content    *string    `json:"content"`
	ToolCalls  []chatCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type chatCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatTool struct {
	Type     string           `json:"type"`
	Function chatToolFunction `json:"function"`
}

type chatToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

func (p *provider) body(contents []*turn, r *request) chatRequest {
	body := chatRequest{
		Model:         p.api.model,
		Messages:      messages(p.system, contents),
		Stream:        true,
		StreamOptions: streamOptions{IncludeUsage: true},
		Temperature:   temperature,
		MaxTokens:     maxTokens,
	}
	if len(r.tools) == 0 {
		return body
	}
	for _, t := range r.tools {
		body.Tools = append(body.Tools, chatTool{Type: "function", Function: chatToolFunction{
			Name: t.Name, Description: t.Description, Parameters: t.Parameters,
		}})
	}
	switch r.choice.Mode {
	case voice.ChoiceNone:
		body.ToolChoice = "none"
	case voice.ChoiceOnly:
		body.ToolChoice = map[string]any{
			"type": "function", "function": map[string]string{"name": r.choice.Name},
		}
	default:
		body.ToolChoice = "auto"
	}
	return body
}

// messages is the context as chat messages: one assistant message per model
// turn, its words and its calls together, and one tool message per result.
func messages(system string, contents []*turn) []chatMessage {
	var out []chatMessage
	if system != "" {
		out = append(out, chatMessage{Role: "system", Content: &system})
	}
	for _, t := range contents {
		switch t.role {
		case roleUser:
			text := t.text()
			out = append(out, chatMessage{Role: "user", Content: &text})
		case roleResults:
			for _, p := range t.parts {
				text := p.text
				out = append(out, chatMessage{Role: "tool", Content: &text, ToolCallID: p.callID})
			}
		case roleModel:
			m := chatMessage{Role: "assistant"}
			if text := t.text(); text != "" {
				m.Content = &text
			}
			for _, p := range t.parts {
				if p.kind == partCall {
					m.ToolCalls = append(m.ToolCalls, chatCall{ID: p.callID, Type: "function",
						Function: chatFunction{Name: p.name, Arguments: p.arguments}})
				}
			}
			if m.Content != nil || len(m.ToolCalls) > 0 {
				out = append(out, m)
			}
		}
	}
	return out
}

// ─── The stream ─────────────────────────────────────────────────────────────

type chatChunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int          `json:"index"`
				ID       string       `json:"id"`
				Function chatFunction `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        *int64 `json:"prompt_tokens"`
		CompletionTokens    *int64 `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

// ModelStream makes one request and reads its stream. The request is written
// out now, while the core holds the context still; it is sent when the stream
// is first read.
func (p *provider) ModelStream(ctx context.Context, contents []*turn, r *request) iter.Seq2[voice.ModelChunk, error] {
	body, err := marshal(p.body(contents, r))
	return func(yield func(voice.ModelChunk, error) bool) {
		if err != nil {
			yield(voice.ModelChunk{}, err)
			return
		}
		stream, err := p.api.open(ctx, body)
		if err != nil {
			yield(voice.ModelChunk{}, err)
			return
		}
		defer stream.Close()

		// Tool calls arrive in pieces, by index: an id and a name, then the
		// arguments a few characters at a time. They are whole once the stream ends.
		calls := map[int]*part{}
		var used *voice.ModelUsage
		for chunk, err := range chunks(stream) {
			if err != nil {
				yield(voice.ModelChunk{}, err)
				return
			}
			if u := chunk.Usage; u != nil {
				used = &voice.ModelUsage{
					Input:       u.PromptTokens,
					CachedInput: u.PromptTokensDetails.CachedTokens,
					Output:      u.CompletionTokens,
				}
			}
			for _, choice := range chunk.Choices {
				if text := choice.Delta.Content; text != "" {
					said := voice.ModelPart{Kind: voice.KindText, Raw: p.NewTextPart(text), Text: text}
					if !yield(voice.ModelChunk{Parts: []voice.ModelPart{said}}, nil) {
						return
					}
				}
				for _, piece := range choice.Delta.ToolCalls {
					call := calls[piece.Index]
					if call == nil {
						call = &part{kind: partCall}
						calls[piece.Index] = call
					}
					if piece.ID != "" {
						call.callID = piece.ID
					}
					if piece.Function.Name != "" {
						call.name = piece.Function.Name
					}
					call.arguments += piece.Function.Arguments
				}
			}
		}

		var parts []voice.ModelPart
		for _, index := range slices.Sorted(maps.Keys(calls)) {
			call := calls[index]
			if call.callID == "" {
				call.callID = fmt.Sprintf("call_%d", index)
			}
			if call.arguments == "" {
				call.arguments = "{}"
			}
			parts = append(parts, voice.ModelPart{Kind: voice.KindCall, Raw: call, Call: call})
		}
		if len(parts) > 0 && !yield(voice.ModelChunk{Parts: parts}, nil) {
			return
		}
		yield(voice.ModelChunk{Finished: true, Usage: used}, nil)
	}
}

// chunks reads server-sent events until [DONE] or the end of the body.
func chunks(body io.Reader) iter.Seq2[chatChunk, error] {
	return func(yield func(chatChunk, error) bool) {
		lines := bufio.NewReader(body)
		for {
			line, readErr := lines.ReadBytes('\n')
			if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				data = bytes.TrimSpace(data)
				if bytes.HasPrefix(data, []byte("[DONE]")) {
					// Read to the end, so the connection serves the next request.
					_, _ = io.Copy(io.Discard, lines)
					return
				}
				var chunk chatChunk
				err := json.Unmarshal(data, &chunk)
				if err == nil && len(chunk.Error) > 0 && string(chunk.Error) != "null" {
					err = fmt.Errorf("the model stopped its stream: %s", chunk.Error)
				}
				if err != nil {
					yield(chatChunk{}, err)
					return
				}
				if !yield(chunk, nil) {
					return
				}
			}
			if errors.Is(readErr, io.EOF) {
				return
			}
			if readErr != nil {
				yield(chatChunk{}, readErr)
				return
			}
		}
	}
}

// open posts body and returns the response's stream. A failure worth another
// try is tried again; nothing has been said yet, so the user hears only a pause.
func (d *DeepSeek) open(ctx context.Context, body []byte) (io.ReadCloser, error) {
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Authorization", "Bearer "+d.key)

		wait := time.Duration(float64(d.pause<<try) * (1 - 0.25*rand.Float64()))
		res, err := d.client.Do(req)
		if err == nil {
			if res.StatusCode == http.StatusOK {
				return res.Body, nil
			}
			said, _ := io.ReadAll(io.LimitReader(res.Body, 2<<10))
			res.Body.Close()
			err = fmt.Errorf("the model answered %s: %s", res.Status, bytes.TrimSpace(said))
			switch code := res.StatusCode; {
			case code == http.StatusRequestTimeout, code == http.StatusConflict,
				code == http.StatusTooManyRequests, code >= 500:
			default:
				return nil, err
			}
			if after, bad := strconv.Atoi(res.Header.Get("Retry-After")); bad == nil && after > 0 {
				wait = time.Duration(after) * time.Second
				if wait > maxRetryAfter {
					return nil, err
				}
			}
		}
		if try == modelRetries || ctx.Err() != nil {
			return nil, err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
