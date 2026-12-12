package harness

import (
	"context"
	"testing"

	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/engine/tools"
)

func TestTheLeanProfileOffersOnlyShellReadAndEdit(t *testing.T) {
	// Arrange
	cfg := &config.Config{}
	cfg.AgentProfile = "lean"
	p := newProfile(cfg, nil, true)

	// Act
	var got []string
	for _, n := range builtinTools {
		if p.allowTool(context.Background(), tools.RunContext{}, n) {
			got = append(got, n)
		}
	}

	// Assert
	if len(got) != len(leanTools) {
		t.Fatalf("tools %v, want %v", got, leanTools)
	}
}
