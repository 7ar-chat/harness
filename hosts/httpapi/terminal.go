package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/hosts/client"
)

// An interactive terminal in a conversation's sandbox, over a WebSocket:
//
//	GET /api/threads/{id}/terminal?cwd=/workspace/sub&cols=120&rows=32   (Upgrade: websocket)
//
// Who may open one: the owner of the conversation, or a member or owner of its project; a viewer is refused (403),
// and someone else's conversation is not found (404). Those answers, and 501 no_sandbox on a server without a
// sandbox, are plain HTTP before the upgrade. Once upgraded the messages are:
//
//	client → server  text   {"type":"input","data":"ls\r"}          keystrokes
//	                 text   {"type":"resize","cols":120,"rows":32}
//	                 binary raw keystrokes
//	server → client  binary what the terminal displays
//	                 text   {"type":"ready"}                         the shell is running
//	                 text   {"type":"exit","code":0}                 the shell ended (the socket then closes)
//	                 text   {"type":"error","code":"not_supported|unavailable|invalid_request","message":"…"}
//
// A sandbox whose backend cannot stream a PTY (OpenSandbox today) answers error not_supported. The socket closes
// after TerminalIdle without a keystroke.

// TerminalIdle closes a terminal nobody typed in for this long.
var TerminalIdle = 30 * time.Minute

const (
	maxTerminalMessage = 64 << 10
	terminalWriteWait  = 10 * time.Second
	terminalOpenWait   = 2 * time.Minute
)

// mayOperate says whether the caller may act inside the conversation's sandbox: not a project viewer.
func mayOperate(c Caller) bool {
	return c.Role == "" || store.RoleAtLeast(c.Role, store.RoleMember)
}

func (s *Server) terminal(w http.ResponseWriter, r *http.Request, c Caller) {
	if !mayOperate(c) {
		writeError(w, http.StatusForbidden, "forbidden", "A viewer cannot open a terminal.")
		return
	}
	id := r.PathValue("id")
	if _, err := s.H.Store.GetThread(r.Context(), c.Login, id); err != nil {
		fail(w, client.ErrNotFound)
		return
	}
	if !s.H.SandboxEnabled() {
		fail(w, client.ErrNoSandbox)
		return
	}
	slog.Info("terminal: opened", "thread_id", id, "actor", c.Actor)
	s.ServeTerminal(w, r, func(ctx context.Context) (sandbox.Sandbox, error) {
		return s.H.Sandboxes.Acquire(ctx, id, c.Login)
	})
}

// ServeTerminal upgrades the request to a WebSocket and bridges it to a terminal in the sandbox open returns. The
// caller has authorised the request; the cwd, cols and rows query parameters set where and how big the shell starts.
// An Extension serves the terminals of its own resources (a workflow run's step) with it.
func (s *Server) ServeTerminal(w http.ResponseWriter, r *http.Request, open func(context.Context) (sandbox.Sandbox, error)) {
	if !websocket.IsWebSocketUpgrade(r) {
		writeError(w, http.StatusBadRequest, "invalid_request", "This route speaks WebSocket.")
		return
	}
	q := r.URL.Query()
	cwd, ok := confineWorkspace(q.Get("cwd"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_path", "The terminal starts inside /workspace.")
		return
	}
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	up := websocket.Upgrader{
		ReadBufferSize: 4 << 10, WriteBufferSize: 32 << 10,
		CheckOrigin: s.terminalOrigin,
		// The upgrade answer goes out through http.Error: keep it in the API's shape.
		Error: func(w http.ResponseWriter, _ *http.Request, status int, reason error) {
			writeError(w, status, "invalid_request", reason.Error())
		},
	}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade answered
	}
	defer conn.Close()
	conn.SetReadLimit(maxTerminalMessage)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()

	ws := &wsWriter{conn: conn}
	octx, ocancel := context.WithTimeout(ctx, terminalOpenWait)
	term, err := openTerminal(octx, ctx, open, sandbox.TerminalRequest{Cwd: cwd, Cols: cols, Rows: rows})
	ocancel()
	if err != nil {
		code, msg := terminalError(err)
		ws.json(map[string]any{"type": "error", "code": code, "message": msg})
		ws.close(websocket.CloseInternalServerErr, code)
		return
	}
	defer term.Close()
	ws.json(map[string]any{"type": "ready"})

	// The terminal's output.
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := term.Read(buf)
			if n > 0 && ws.binary(buf[:n]) != nil {
				cancel()
				return
			}
			if err != nil {
				<-term.Done()
				ws.json(map[string]any{"type": "exit", "code": term.ExitCode()})
				ws.close(websocket.CloseNormalClosure, "exited")
				cancel()
				return
			}
		}
	}()

	// Keep-alive pings, and the idle limit.
	idle := time.NewTimer(TerminalIdle)
	defer idle.Stop()
	typed := make(chan struct{}, 1)
	go func() {
		ping := time.NewTicker(s.O.PingEvery)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-typed:
				idle.Reset(TerminalIdle)
			case <-idle.C:
				ws.close(websocket.CloseGoingAway, "idle")
				cancel()
				return
			case <-ping.C:
				if ws.ping() != nil {
					cancel()
					return
				}
			}
		}
	}()
	go func() { <-ctx.Done(); _ = conn.Close() }() // unblocks ReadMessage

	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		select {
		case typed <- struct{}{}:
		default:
		}
		if kind == websocket.BinaryMessage {
			if _, err := term.Write(data); err != nil {
				return
			}
			continue
		}
		var m struct {
			Type       string `json:"type"`
			Data       string `json:"data"`
			Cols, Rows int
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "input":
			if _, err := term.Write([]byte(m.Data)); err != nil {
				return
			}
		case "resize":
			if m.Cols > 0 && m.Rows > 0 {
				_ = term.Resize(min(m.Cols, 1000), min(m.Rows, 1000))
			}
		}
	}
}

// openTerminal acquires the sandbox within octx and opens the terminal for the life of ctx.
func openTerminal(octx, ctx context.Context, open func(context.Context) (sandbox.Sandbox, error), req sandbox.TerminalRequest) (sandbox.Terminal, error) {
	sb, err := open(octx)
	if err != nil {
		return nil, err
	}
	return sandbox.OpenTerminal(ctx, sb, req)
}

func terminalError(err error) (code, msg string) {
	switch {
	case errors.Is(err, sandbox.ErrInteractiveUnsupported):
		return "not_supported", "This sandbox cannot open an interactive terminal."
	case errors.Is(err, sandbox.ErrDisabled):
		return "no_sandbox", "This server has no sandbox."
	case errors.Is(err, sandbox.ErrQuota):
		return "quota", "The sandbox quota is reached: close another conversation's sandbox first."
	case errors.Is(err, sandbox.ErrNotFound):
		return "invalid_path", "That directory does not exist in the workspace."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, sandbox.ErrUnavailable):
		return "unavailable", "The sandbox is not reachable right now. Try again in a moment."
	}
	slog.Warn("terminal: open failed", "error", err)
	return "unavailable", "The terminal could not be opened."
}

// confineWorkspace cleans a start directory; "" is the workspace. Anything outside /workspace is refused.
func confineWorkspace(p string) (string, bool) {
	if p == "" {
		return sandbox.Workspace, true
	}
	if strings.ContainsRune(p, 0) {
		return "", false
	}
	if !strings.HasPrefix(p, "/") {
		p = sandbox.Workspace + "/" + p
	}
	p = path.Clean(p)
	return p, p == sandbox.Workspace || strings.HasPrefix(p, sandbox.Workspace+"/")
}

// terminalOrigin admits a browser upgrade only from this server's own origin or one listed by name: a WebSocket has
// no CORS preflight and carries the session cookie, so "*" in AllowedOrigins does not extend to terminals.
func (s *Server) terminalOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || sameOrigin(origin, r.Host) {
		return true
	}
	for _, a := range s.O.AllowedOrigins {
		if a != "*" && strings.EqualFold(strings.TrimRight(a, "/"), origin) {
			return true
		}
	}
	return false
}

// wsWriter serialises writes (a gorilla connection takes one writer at a time).
type wsWriter struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func (w *wsWriter) write(kind int, data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(terminalWriteWait))
	return w.conn.WriteMessage(kind, data)
}

func (w *wsWriter) binary(b []byte) error { return w.write(websocket.BinaryMessage, b) }

func (w *wsWriter) json(v any) {
	b, _ := json.Marshal(v)
	_ = w.write(websocket.TextMessage, b)
}

func (w *wsWriter) ping() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(terminalWriteWait))
}

func (w *wsWriter) close(code int, reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
}
