//go:build unix

package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/7ar-chat/harness/core/sandbox"
)

// terminalEnv is what the interactive shell inherits from the server: enough to find programs and render text, and
// nothing else (the server's own environment holds its API keys and database URLs, which a person at the terminal
// has no business reading).
var terminalEnv = []string{"PATH", "LANG", "LC_ALL", "LC_CTYPE", "USER", "LOGNAME", "TZ"}

// OpenTerminal starts an interactive shell on a pseudo-terminal in the workspace. The start directory must be inside
// /workspace, HOME is the workspace, the shell's history is kept out of it, and a bash shell reads no startup file
// (a project's .bashrc in the workspace is not run on the operator's behalf). As with Exec, the shell runs with the
// server user's rights: the local backend confines paths, not processes.
func (in *Instance) OpenTerminal(ctx context.Context, req sandbox.TerminalRequest) (sandbox.Terminal, error) {
	dir := in.ws
	if req.Cwd != "" {
		v := cleanVirtual(req.Cwd)
		if v != sandbox.Workspace && !strings.HasPrefix(v, sandbox.Workspace+"/") {
			return nil, fmt.Errorf("the terminal starts inside %s, not in %s", sandbox.Workspace, v)
		}
		h, err := in.host(v)
		if err != nil {
			return nil, err
		}
		real, err := filepath.EvalSymlinks(h)
		if err != nil {
			return nil, sandbox.ErrNotFound
		}
		if real != in.ws && !strings.HasPrefix(real, in.ws+string(filepath.Separator)) { // a symlink out of the workspace
			return nil, fmt.Errorf("the terminal starts inside %s", sandbox.Workspace)
		}
		dir = real
	}
	if err := os.MkdirAll(in.sys, 0o755); err != nil {
		return nil, err
	}
	var args []string
	if filepath.Base(in.shell) == "bash" {
		args = []string{"--noprofile", "--norc", "-i"}
	} else {
		args = []string{"-i"}
	}
	cmd := exec.Command(in.shell, args...)
	cmd.Dir = dir
	for _, k := range terminalEnv {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+in.ws, "TERM=xterm-256color", "COLORTERM=truecolor", "SHELL="+in.shell,
		"HISTFILE="+filepath.Join(in.sys, "terminal_history"), "PS1=\\W \\$ ", "HARNESS_WORKSPACE="+in.ws)
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, k+"="+in.mapEnv(k, v))
	}
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: clampSize(req.Cols, 80), Rows: clampSize(req.Rows, 24)})
	if err != nil {
		return nil, fmt.Errorf("local sandbox: start the terminal: %w", err)
	}
	t := &terminal{f: f, cmd: cmd, done: make(chan struct{}), code: -1}
	go t.wait()
	context.AfterFunc(ctx, func() { _ = t.Close() })
	return t, nil
}

func clampSize(n, def int) uint16 {
	if n <= 0 {
		return uint16(def)
	}
	return uint16(min(n, 1000))
}

// terminal is a shell on a PTY. pty.Start makes the shell a session leader, so its pid is the process group of every
// job it starts: Close signals the whole group.
type terminal struct {
	f      *os.File
	cmd    *exec.Cmd
	done   chan struct{}
	mu     sync.Mutex
	code   int
	closed sync.Once
}

func (t *terminal) wait() {
	err := t.cmd.Wait()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	t.mu.Lock()
	t.code = code
	t.mu.Unlock()
	close(t.done)
}

func (t *terminal) Read(p []byte) (int, error) {
	n, err := t.f.Read(p)
	if err != nil && n == 0 && errors.Is(err, syscall.EIO) { // Linux: the shell exited and the PTY's slave side closed
		return 0, os.ErrClosed
	}
	return n, err
}

func (t *terminal) Write(p []byte) (int, error) { return t.f.Write(p) }

func (t *terminal) Resize(cols, rows int) error {
	return pty.Setsize(t.f, &pty.Winsize{Cols: clampSize(cols, 80), Rows: clampSize(rows, 24)})
}

func (t *terminal) Done() <-chan struct{} { return t.done }

func (t *terminal) ExitCode() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.code
}

// Close hangs the session up (SIGHUP to the shell's group, then SIGKILL after two seconds) and closes the PTY.
func (t *terminal) Close() error {
	t.closed.Do(func() {
		pid := t.cmd.Process.Pid
		select {
		case <-t.done:
		default:
			_ = syscall.Kill(-pid, syscall.SIGHUP)
			go func() {
				select {
				case <-t.done:
				case <-time.After(2 * time.Second):
				}
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}()
		}
		_ = t.f.Close()
	})
	return nil
}
