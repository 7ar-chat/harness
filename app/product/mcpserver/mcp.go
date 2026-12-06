package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/time/rate"

	"github.com/7ar-chat/harness/core/apitoken"
	"github.com/7ar-chat/harness/core/work"
)

// Instructions is what the MCP server tells a client's model about itself.
const Instructions = `This is 7ar, an agent factory: coding agents work on the person's projects as sessions, unattended tasks (which end in pull requests), requirements and workflow runs. You act as the person.
- Start with whats_waiting or list_work to see what needs the person and who is on what. Read an item with get_work before acting on it.
- Before starting work, the server checks for work in progress, work done and decisions against it. When create_work reports related work, show it to the person and only resubmit with acknowledged after they confirm.
- Approvals from a chat are limited by each project's setting; when an action must be taken in the web app, give the person the link.
- Show the tool and its input before approving a tool call. Be brief: titles and projects, links when useful.`

// Options configures the MCP endpoint.
type Options struct {
	Deps
	// Tokens authenticates requests (Authorization: Bearer <personal access token>). Required.
	Tokens apitoken.Store
	// Allowed reports whether login may still use the product (an approved, not disabled account). Nil: everyone with
	// an active token.
	Allowed func(ctx context.Context, login string) (bool, error)
	// Rate and Burst limit the requests of one token (default 2 per second, bursts of 30).
	Rate  rate.Limit
	Burst int
	// Version is reported to clients.
	Version string
	// Now is the clock (default time.Now).
	Now func() time.Time
	// MaxBody bounds a request body (default 1 MiB).
	MaxBody int64
}

type ctxKey struct{}

// caller is the authenticated token behind a request.
type caller struct {
	Login, TokenID, TokenName string
}

// NewServer returns the MCP server with every tool, each run as the token's owner from ChannelMCP.
func NewServer(d Deps, version string) *mcp.Server {
	if version == "" {
		version = "dev"
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "7ar", Title: "7ar agent factory", Version: version}, &mcp.ServerOptions{Instructions: Instructions})
	for _, t := range Tools() {
		ro := t.ReadOnly
		destructive := t.Destructive
		s.AddTool(&mcp.Tool{
			Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: t.Input,
			Annotations: &mcp.ToolAnnotations{Title: t.Title, ReadOnlyHint: ro, DestructiveHint: &destructive, OpenWorldHint: new(bool)},
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var ti *auth.TokenInfo
			if req.Extra != nil {
				ti = req.Extra.TokenInfo
			}
			if ti == nil || ti.UserID == "" {
				return nil, errors.New("unauthenticated")
			}
			login := ti.UserID
			tokenID, _ := ti.Extra["token_id"].(string)
			start := time.Now()
			res := Call(ctx, d, work.Actor{Login: login, Channel: work.ChannelMCP}, t.Name, req.Params.Arguments)
			slog.Info("mcp: tool call", "tool", t.Name, "login", login, "token_id", tokenID, "error", res.IsError, "ms", time.Since(start).Milliseconds())
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: res.Text}}, IsError: res.IsError}, nil
		})
	}
	return s
}

// NewHandler returns the MCP endpoint over Streamable HTTP, authenticated by personal access tokens only: a browser
// session cookie does not authenticate it. A missing, unknown, revoked or expired token answers 401; a token over its
// rate answers 429. The handler is stateless (no session is kept between requests), so it works behind several
// replicas.
func NewHandler(o Options) http.Handler {
	if o.Tokens == nil {
		panic("mcpserver: NewHandler needs a token store")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Rate == 0 {
		o.Rate = 2
	}
	if o.Burst == 0 {
		o.Burst = 30
	}
	if o.MaxBody == 0 {
		o.MaxBody = 1 << 20
	}
	srv := NewServer(o.Deps, o.Version)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless: true,
		// The localhost guard refuses a request that reached a loopback listener with another Host: exactly what a
		// reverse proxy in front of harness-web does. DNS rebinding cannot forge the bearer token, and the web server
		// keeps its own Host and Origin guards.
		DisableLocalhostProtection: true,
	})
	v := &verifier{o: o, touched: map[string]time.Time{}}
	lim := &limiter{rate: o.Rate, burst: o.Burst, m: map[string]*limiterEntry{}}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ti := auth.TokenInfoFromContext(r.Context())
		id, _ := ti.Extra["token_id"].(string)
		if !lim.allow(id, o.Now()) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limit exceeded for this token", http.StatusTooManyRequests)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, o.MaxBody)
		h.ServeHTTP(w, r)
	})
	authed := auth.RequireBearerToken(v.verify, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(inner)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		authed.ServeHTTP(w, r)
	})
}

// verifier checks a bearer token against the store.
type verifier struct {
	o       Options
	mu      sync.Mutex
	touched map[string]time.Time // token id → last time its last-used time was written
}

// touchEvery bounds how often a token's last-used time is written.
const touchEvery = time.Minute

func (v *verifier) verify(ctx context.Context, secret string, r *http.Request) (*auth.TokenInfo, error) {
	if !apitoken.LooksLike(secret) {
		return nil, fmt.Errorf("%w: not a personal access token", auth.ErrInvalidToken)
	}
	t, err := v.o.Tokens.ByHash(ctx, apitoken.Hash(secret))
	if errors.Is(err, apitoken.ErrNotFound) {
		slog.Warn("mcp: unknown token", "remote", r.RemoteAddr)
		return nil, auth.ErrInvalidToken
	}
	if err != nil {
		return nil, fmt.Errorf("token lookup failed: %w", err)
	}
	now := v.o.Now()
	if !t.Active(now) {
		slog.Warn("mcp: revoked or expired token", "login", t.Login, "token_id", t.ID)
		return nil, fmt.Errorf("%w: revoked or expired", auth.ErrInvalidToken)
	}
	if v.o.Allowed != nil {
		ok, err := v.o.Allowed(ctx, t.Login)
		if err != nil {
			return nil, fmt.Errorf("account check failed: %w", err)
		}
		if !ok {
			slog.Warn("mcp: token of an inactive account", "login", t.Login, "token_id", t.ID)
			return nil, fmt.Errorf("%w: account not active", auth.ErrInvalidToken)
		}
	}
	v.touch(ctx, t, now)
	ti := &auth.TokenInfo{UserID: t.Login, Extra: map[string]any{"token_id": t.ID, "token_name": t.Name}}
	if t.ExpiresAt != nil {
		ti.Expiration = *t.ExpiresAt
	}
	return ti, nil
}

// touch records the use of t, at most once a minute per token and replica.
func (v *verifier) touch(ctx context.Context, t apitoken.Token, now time.Time) {
	v.mu.Lock()
	last, ok := v.touched[t.ID]
	if !ok && t.LastUsedAt != nil {
		last, ok = *t.LastUsedAt, true
	}
	due := !ok || now.Sub(last) >= touchEvery
	if due {
		v.touched[t.ID] = now
	}
	v.mu.Unlock()
	if !due {
		return
	}
	slog.Info("mcp: token used", "login", t.Login, "token_id", t.ID, "token_name", t.Name)
	if err := v.o.Tokens.Touch(ctx, t.ID, now); err != nil {
		slog.Warn("mcp: recording token use failed", "token_id", t.ID, "error", err)
	}
}

// limiter is a token bucket per access token.
type limiter struct {
	rate  rate.Limit
	burst int
	mu    sync.Mutex
	m     map[string]*limiterEntry
}

type limiterEntry struct {
	l    *rate.Limiter
	seen time.Time
}

func (l *limiter) allow(id string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.m[id]
	if !ok {
		if len(l.m) > 10000 { // forget idle tokens
			for k, v := range l.m {
				if now.Sub(v.seen) > 10*time.Minute {
					delete(l.m, k)
				}
			}
		}
		e = &limiterEntry{l: rate.NewLimiter(l.rate, l.burst)}
		l.m[id] = e
	}
	e.seen = now
	return e.l.AllowN(now, 1)
}
