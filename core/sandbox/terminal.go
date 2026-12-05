package sandbox

import (
	"context"
	"errors"
	"io"
	"sync"
)

// ErrInteractiveUnsupported means the sandbox's backend cannot open an interactive terminal (its API has no PTY or
// stdin stream). Callers answer it as "not supported", not as a failure.
var ErrInteractiveUnsupported = errors.New("this sandbox cannot open an interactive terminal")

// TerminalRequest opens an interactive shell.
type TerminalRequest struct {
	// Cwd is the sandbox directory the shell starts in (default Workspace). It must be Workspace or below.
	Cwd string
	// Cols and Rows are the initial size of the terminal (default 80x24).
	Cols, Rows int
	// Env is added to the shell's environment.
	Env map[string]string
}

// Terminal is a shell attached to a pseudo-terminal in a sandbox: Read returns what the terminal displays, Write
// types into it.
type Terminal interface {
	io.Reader
	io.Writer
	// Resize changes the size of the terminal (the shell gets SIGWINCH).
	Resize(cols, rows int) error
	// Close ends the shell (and every process it started in its session) and releases the terminal. Idempotent.
	Close() error
	// Done is closed once the shell has exited.
	Done() <-chan struct{}
	// ExitCode is the shell's exit status once Done is closed (-1 when it was killed).
	ExitCode() int
}

// Interactive is a sandbox that can open an interactive terminal. Backends whose API cannot stream a PTY do not
// implement it.
type Interactive interface {
	OpenTerminal(ctx context.Context, req TerminalRequest) (Terminal, error)
}

// InteractiveOf returns the terminal access of sb, looking through the wrappers a Manager puts around a sandbox;
// nil when the backend has none. A terminal opened through a managed sandbox keeps the sandbox alive while it is open.
func InteractiveOf(sb Sandbox) Interactive {
	for {
		switch v := sb.(type) {
		case managed:
			if _, ok := v.Instance.(Interactive); ok {
				return keptAlive{v}
			}
			return nil
		case Interactive:
			return v
		case noticed:
			sb = v.Sandbox
		case recreated:
			sb = v.Sandbox
		default:
			return nil
		}
	}
}

// OpenTerminal opens a terminal in sb, or fails with ErrInteractiveUnsupported.
func OpenTerminal(ctx context.Context, sb Sandbox, req TerminalRequest) (Terminal, error) {
	it := InteractiveOf(sb)
	if it == nil {
		return nil, ErrInteractiveUnsupported
	}
	if req.Cols <= 0 {
		req.Cols = 80
	}
	if req.Rows <= 0 {
		req.Rows = 24
	}
	return it.OpenTerminal(ctx, req)
}

// keptAlive renews a managed sandbox for as long as a terminal on it is open, like a running command.
type keptAlive struct{ s managed }

func (k keptAlive) OpenTerminal(ctx context.Context, req TerminalRequest) (Terminal, error) {
	t, err := k.s.Instance.(Interactive).OpenTerminal(ctx, req)
	if err != nil {
		return nil, err
	}
	stop := k.s.m.keepAlive(context.WithoutCancel(ctx), k.s.Instance)
	go func() {
		<-t.Done()
		stop()
	}()
	return &stopOnClose{Terminal: t, stop: stop}, nil
}

type stopOnClose struct {
	Terminal
	stop func()
	once sync.Once
}

func (s *stopOnClose) Close() error {
	err := s.Terminal.Close()
	s.once.Do(s.stop)
	return err
}
