package httpapi

import (
	"net/http/httptest"
	"testing"
)

func TestOnlyOwnersAndMembersOperateATerminal(t *testing.T) {
	for role, want := range map[string]bool{"": true, "owner": true, "member": true, "viewer": false, "stranger": false} {
		if got := mayOperate(Caller{Login: "a", Actor: "a", Role: role}); got != want {
			t.Errorf("role %q: %v, want %v", role, got, want)
		}
	}
}

func TestATerminalOriginMustBeThisServerOrNamedNotAWildcard(t *testing.T) {
	s := &Server{O: Options{AllowedOrigins: []string{"*", "https://app.example/"}}}
	for origin, want := range map[string]bool{
		"":                       true, // not a browser
		"http://harness.local":   true, // same origin
		"https://app.example":    true,
		"https://evil.example":   false, // "*" does not cover terminals
		"http://harness.local:1": false,
	} {
		r := httptest.NewRequest("GET", "http://harness.local/api/threads/x/terminal", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if got := s.terminalOrigin(r); got != want {
			t.Errorf("origin %q: %v, want %v", origin, got, want)
		}
	}
}

func TestTheTerminalStartsInsideTheWorkspace(t *testing.T) {
	for in, want := range map[string]string{"": "/workspace", "src": "/workspace/src", "/workspace/a/../b": "/workspace/b", "/etc": "", "../x": "", "/workspace/../etc": "", "/workspacex": ""} {
		got, ok := confineWorkspace(in)
		if (want == "") == ok || ok && got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
}
