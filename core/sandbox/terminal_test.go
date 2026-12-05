package sandbox_test

import (
	"errors"
	"io"
	"testing"
	"time"

	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
)

func TestASandboxWithoutTerminalsSaysSo(t *testing.T) {
	// Arrange
	r := newRig(t, sandbox.ManagerOptions{})
	r.thread("t1", "alice")
	sb, err := r.mgr.Acquire(bg, "t1", "alice")
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = sandbox.OpenTerminal(bg, sb, sandbox.TerminalRequest{})

	// Assert
	if !errors.Is(err, sandbox.ErrInteractiveUnsupported) || sandbox.InteractiveOf(sb) != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestATerminalOpensThroughTheManagersWrappersWithADefaultSize(t *testing.T) {
	// Arrange
	r := newRig(t, sandbox.ManagerOptions{})
	r.backend.Terminals = true
	r.thread("t1", "alice")
	sb, err := r.mgr.Acquire(bg, "t1", "alice") // a fresh sandbox: wrapped as created and noticed
	if err != nil {
		t.Fatal(err)
	}

	// Act
	term, err := sandbox.OpenTerminal(bg, sb, sandbox.TerminalRequest{Cwd: "/workspace/x"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = term.Write([]byte("hi\n"))
	got := make([]byte, 3)
	_, _ = io.ReadFull(term, got)
	_ = term.Close()

	// Assert
	opened := r.backend.Interactive(sb.ID()).Opened()
	if string(got) != "hi\n" || len(opened) != 1 || opened[0].Cols != 80 || opened[0].Rows != 24 || opened[0].Cwd != "/workspace/x" {
		t.Fatalf("got %q, opened %+v", got, opened)
	}
	select {
	case <-term.Done():
	case <-time.After(time.Second):
		t.Fatal("Close did not end the terminal")
	}
}

func TestAnOpenTerminalKeepsTheSandboxAlive(t *testing.T) {
	// Arrange
	r := newRig(t, sandbox.ManagerOptions{Timeout: 90 * time.Millisecond, RenewEvery: 30 * time.Millisecond})
	r.backend.Terminals = true
	r.thread("t1", "alice")
	sb, err := r.mgr.Acquire(bg, "t1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	fake := r.backend.Created()[0]

	// Act
	term, err := sandbox.OpenTerminal(bg, sb, sandbox.TerminalRequest{})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	_ = term.Close()
	after := fake.Renewals()
	time.Sleep(100 * time.Millisecond)

	// Assert
	if after == 0 {
		t.Fatal("the sandbox was not renewed while the terminal was open")
	}
	if fake.Renewals() != after {
		t.Fatal("renewals went on after the terminal closed")
	}
}

var _ sandbox.Interactive = (*sandboxtest.Interactive)(nil)
