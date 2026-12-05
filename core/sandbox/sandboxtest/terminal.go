package sandboxtest

import (
	"context"
	"io"
	"strings"
	"sync"

	"github.com/7ar-chat/harness/core/sandbox"
)

// Interactive is a fake sandbox that also opens terminals (sandbox.Interactive). Its terminal is an echo: what is
// typed is displayed back, "exit N" ends it with code N, and Resize is recorded.
type Interactive struct {
	*Sandbox
	mu     sync.Mutex
	opened []sandbox.TerminalRequest
	terms  []*Terminal
}

// NewInteractive wraps sb.
func NewInteractive(sb *Sandbox) *Interactive { return &Interactive{Sandbox: sb} }

// OpenTerminal implements sandbox.Interactive.
func (s *Interactive) OpenTerminal(ctx context.Context, req sandbox.TerminalRequest) (sandbox.Terminal, error) {
	r, w := io.Pipe()
	t := &Terminal{r: r, w: w, out: make(chan []byte, 1024), done: make(chan struct{}), cols: req.Cols, rows: req.Rows}
	go t.pump()
	s.mu.Lock()
	s.opened = append(s.opened, req)
	s.terms = append(s.terms, t)
	s.mu.Unlock()
	context.AfterFunc(ctx, func() { _ = t.Close() })
	return t, nil
}

// Opened returns the requests of the terminals opened so far.
func (s *Interactive) Opened() []sandbox.TerminalRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sandbox.TerminalRequest(nil), s.opened...)
}

// Terminals returns the terminals opened so far.
func (s *Interactive) Terminals() []*Terminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*Terminal(nil), s.terms...)
}

// Terminal is the echo terminal of Interactive.
type Terminal struct {
	r          *io.PipeReader
	w          *io.PipeWriter
	out        chan []byte // what Write echoes, delivered to the pipe in order (a Write never waits for a reader)
	mu         sync.Mutex
	line       strings.Builder
	cols, rows int
	code       int
	done       chan struct{}
	once       sync.Once
}

func (t *Terminal) Read(p []byte) (int, error) { return t.r.Read(p) }

// pump delivers the echo, then ends the output once the terminal is done.
func (t *Terminal) pump() {
	for {
		select {
		case b := <-t.out:
			if _, err := t.w.Write(b); err != nil {
				return
			}
		case <-t.done:
			for {
				select {
				case b := <-t.out:
					if _, err := t.w.Write(b); err != nil {
						return
					}
				default:
					_ = t.w.Close()
					return
				}
			}
		}
	}
}

func (t *Terminal) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.line.Write(p)
	var exit string
	for {
		s := t.line.String()
		i := strings.IndexAny(s, "\r\n")
		if i < 0 {
			break
		}
		if l := strings.TrimSpace(s[:i]); strings.HasPrefix(l, "exit") {
			exit = strings.TrimSpace(strings.TrimPrefix(l, "exit"))
		}
		t.line.Reset()
		t.line.WriteString(s[i+1:])
	}
	t.mu.Unlock()
	if t.Closed() {
		return 0, io.ErrClosedPipe
	}
	t.out <- append([]byte(nil), p...)
	if exit != "" || strings.Contains(string(p), "exit\n") {
		code := 0
		for _, c := range exit {
			if c >= '0' && c <= '9' {
				code = code*10 + int(c-'0')
			}
		}
		t.finish(code)
	}
	return len(p), nil
}

// Resize records the size.
func (t *Terminal) Resize(cols, rows int) error {
	t.mu.Lock()
	t.cols, t.rows = cols, rows
	t.mu.Unlock()
	return nil
}

// Size is the last size set.
func (t *Terminal) Size() (cols, rows int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cols, t.rows
}

func (t *Terminal) finish(code int) {
	t.once.Do(func() {
		t.mu.Lock()
		t.code = code
		t.mu.Unlock()
		close(t.done)
	})
}

// Close ends the terminal (exit code -1 when it was still open).
func (t *Terminal) Close() error {
	t.finish(-1)
	return nil
}

// Closed reports whether the terminal has ended.
func (t *Terminal) Closed() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func (t *Terminal) Done() <-chan struct{} { return t.done }

func (t *Terminal) ExitCode() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.code
}
