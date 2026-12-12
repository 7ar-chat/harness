package config_test

import (
	"strings"
	"testing"

	"github.com/7ar-chat/harness/config"
)

func TestAgentProfileAcceptsOnlyCoding(t *testing.T) {
	for value, ok := range map[string]bool{"": true, "coding": true, "Coding": true, "lean": false, "work": false, "minimal": false, "wizard": false} {
		t.Run(value, func(t *testing.T) {
			// Arrange
			t.Setenv("LLM_PROVIDER", "openai")
			t.Setenv("LLM_MODELS", "m")
			t.Setenv("AGENT_PROFILE", value)

			// Act
			cfg, err := config.Load()

			// Assert
			if ok && (err != nil || cfg.SandboxProfile() != "coding") {
				t.Fatalf("err %v", err)
			}
			if !ok && (err == nil || !strings.Contains(err.Error(), "AGENT_PROFILE")) {
				t.Fatalf("%q accepted: %v", value, err)
			}
		})
	}
}
