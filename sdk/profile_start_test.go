package harness_test

import (
	"testing"

	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/sdk"
)

func TestAHarnessStartsWithTheCodingProfile(t *testing.T) {
	// Arrange
	t.Setenv("LLM_PROVIDER", "openai")
	t.Setenv("LLM_API_KEY", "k")
	t.Setenv("LLM_MODELS", "m")
	t.Setenv("LLM_DEFAULT_MODEL", "m")
	t.Setenv("AGENT_PROFILE", "coding")
	t.Setenv("SANDBOX_BACKEND", "local")
	t.Setenv("LOCAL_WORKSPACE", t.TempDir())
	t.Setenv("LOCAL_STATE_DIR", t.TempDir())
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = harness.New(harness.Options{Config: cfg})

	// Assert: every feature of the profile finds the features it requires.
	if err != nil {
		t.Fatal(err)
	}
}
