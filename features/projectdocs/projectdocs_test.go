package projectdocs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/adapters/store/memstore"
	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/features/projectdocs"
)

func manager(t *testing.T, files map[string]string) (sandbox.Manager, string) {
	t.Helper()
	be := sandboxtest.NewBackend()
	be.OnCreate = func(s *sandboxtest.Sandbox) {
		for p, c := range files {
			s.Put(p, c)
		}
	}
	st := memstore.New()
	th, err := st.CreateThread(context.Background(), "u", "")
	if err != nil {
		t.Fatal(err)
	}
	mgr := sandbox.NewManager(be, st, nil, sandbox.ManagerOptions{MaxPerUser: 5})
	if _, err := mgr.Acquire(context.Background(), th.ID, "u"); err != nil { // as a tool call would have
		t.Fatal(err)
	}
	return mgr, th.ID
}

func input(thread string) agent.Input {
	return agent.Input{Run: &store.Run{ThreadID: thread, UserLogin: "u"}, Sandbox: true}
}

func TestSectionRendersAgentsMd(t *testing.T) {
	// Arrange
	mgr, th := manager(t, map[string]string{"/workspace/AGENTS.md": "Run `make test`.\n"})

	// Act
	got := projectdocs.Section(mgr)(context.Background(), input(th))

	// Assert
	if !strings.Contains(got, "Run `make test`.") || !strings.Contains(got, `file="AGENTS.md"`) {
		t.Fatalf("section %q", got)
	}
}

func TestSectionFallsBackToClaudeMdAndSkipsWhenAbsent(t *testing.T) {
	// Arrange
	m1, th1 := manager(t, map[string]string{"/workspace/CLAUDE.md": "use tabs"})
	m2, th2 := manager(t, nil)
	withClaude, empty := projectdocs.Section(m1), projectdocs.Section(m2)

	// Act
	a := withClaude(context.Background(), input(th1))
	b := empty(context.Background(), input(th2))

	// Assert
	if !strings.Contains(a, `file="CLAUDE.md"`) || !strings.Contains(a, "use tabs") {
		t.Fatalf("got %q", a)
	}
	if b != "" {
		t.Fatalf("got %q", b)
	}
}
