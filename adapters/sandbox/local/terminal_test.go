//go:build unix

package local_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/sandbox"
)

// screen collects what a terminal displays.
type screen struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *screen) pump(t sandbox.Terminal) {
	p := make([]byte, 4096)
	for {
		n, err := t.Read(p)
		s.mu.Lock()
		s.buf.Write(p[:n])
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (s *screen) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := s.buf.String()
		s.mu.Unlock()
		if strings.Contains(got, want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Fatalf("the terminal never showed %q; it shows:\n%s", want, s.buf.String())
}

func open(t *testing.T, sb sandbox.Sandbox, req sandbox.TerminalRequest) (sandbox.Terminal, *screen) {
	t.Helper()
	term, err := sandbox.OpenTerminal(context.Background(), sb, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = term.Close()
		// The shell may still write into its state directory (history) as it exits: let it finish before the
		// temporary directory is removed.
		select {
		case <-term.Done():
		case <-time.After(5 * time.Second):
		}
	})
	sc := &screen{}
	go sc.pump(term)
	return term, sc
}

func TestTheTerminalRunsAShellInTheWorkspaceWithoutTheServersSecrets(t *testing.T) {
	// Arrange
	t.Setenv("ANTHROPIC_API_KEY", "sk-secret")
	sb, ws := newSandbox(t)
	if err := os.WriteFile(filepath.Join(ws, "marker.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	term, sc := open(t, sb, sandbox.TerminalRequest{Cols: 100, Rows: 30})

	// Act
	_, _ = term.Write([]byte("cat marker.txt; echo \"[key=${ANTHROPIC_API_KEY:-none}] [size=$(stty size)]\"\n"))

	// Assert
	sc.waitFor(t, "hello")
	sc.waitFor(t, "[key=none]")
	sc.waitFor(t, "[size=30 100]")
}

func TestTheTerminalResizesAndReportsTheExitCode(t *testing.T) {
	// Arrange
	sb, _ := newSandbox(t)
	term, sc := open(t, sb, sandbox.TerminalRequest{})

	// Act
	if err := term.Resize(132, 40); err != nil {
		t.Fatal(err)
	}
	_, _ = term.Write([]byte("echo \"[size=$(stty size)]\"; exit 3\n"))

	// Assert
	sc.waitFor(t, "[size=40 132]")
	select {
	case <-term.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the shell did not exit")
	}
	if term.ExitCode() != 3 {
		t.Fatalf("exit code %d, want 3", term.ExitCode())
	}
}

func TestTheTerminalStartsInASubdirectoryButNeverOutsideTheWorkspace(t *testing.T) {
	// Arrange
	sb, ws := newSandbox(t)
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(ws, "escape")); err != nil {
		t.Fatal(err)
	}

	// Act
	term, sc := open(t, sb, sandbox.TerminalRequest{Cwd: "/workspace/sub"})
	_, _ = term.Write([]byte("echo \"[in=$(basename \"$PWD\")]\"\n"))

	// Assert
	sc.waitFor(t, "[in=sub]")
	for _, bad := range []string{"/etc", "/workspace/../etc", "/tmp", "/workspace/escape", "/workspace/missing"} {
		if _, err := sandbox.OpenTerminal(context.Background(), sb, sandbox.TerminalRequest{Cwd: bad}); err == nil {
			t.Errorf("a terminal opened in %s", bad)
		}
	}
}

func TestClosingTheTerminalEndsTheShellAndItsJobs(t *testing.T) {
	// Arrange
	sb, _ := newSandbox(t)
	term, sc := open(t, sb, sandbox.TerminalRequest{})
	_, _ = term.Write([]byte("sleep 300 & echo started\n"))
	sc.waitFor(t, "started")

	// Act
	_ = term.Close()

	// Assert
	select {
	case <-term.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the shell outlived Close")
	}
}

func TestCancellingTheContextClosesTheTerminal(t *testing.T) {
	// Arrange
	sb, _ := newSandbox(t)
	ctx, cancel := context.WithCancel(context.Background())
	term, err := sandbox.OpenTerminal(ctx, sb, sandbox.TerminalRequest{})
	if err != nil {
		t.Fatal(err)
	}
	go (&screen{}).pump(term)

	// Act
	cancel()

	// Assert
	select {
	case <-term.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the shell outlived its context")
	}
}
