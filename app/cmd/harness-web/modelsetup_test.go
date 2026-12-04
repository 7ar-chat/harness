package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/ai/llm"
	"github.com/7ar-chat/harness/config"
)

// setupEnv isolates the configuration: an empty user folder, no key in the environment.
func setupEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv(config.HomeEnv, home)
	t.Setenv(config.NoUserDirEnv, "")
	for _, k := range []string{"LLM_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "LLM_PROVIDER", "LLM_BASE_URL", "LLM_MODELS", "LLM_DEFAULT_MODEL"} {
		t.Setenv(k, "")
	}
	t.Chdir(t.TempDir())
	return home
}

func TestModelSetupWithoutAKeyIsNotConfiguredAndConnectStoresTheKey(t *testing.T) {
	// Arrange
	setupEnv(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	m := newModelSetup(cfg, "")
	m.discover = func(_ context.Context, o llm.Options) ([]string, error) {
		if o.APIKey != "sk-new" {
			return nil, errors.New("401")
		}
		return []string{"claude-x"}, nil
	}

	// Act and assert: nothing is configured, both built-in providers are offered
	st := m.Status(context.Background())
	if st.Configured || st.Provider != "" || len(st.Providers) < 2 || st.Providers[0].Name != "openai" || st.Providers[1].Name != "anthropic" {
		t.Fatalf("status = %+v", st)
	}
	if _, err := m.Connect(context.Background(), "anthropic", "", ""); err == nil || !strings.Contains(err.Error(), "no API key") {
		t.Fatalf("connect without a key: %v", err)
	}
	if _, err := m.Connect(context.Background(), "../x", "k", ""); err == nil {
		t.Fatal("a bad provider name was accepted")
	}

	// The models come from the pasted key; a refused key is an error that does not echo it
	ids, err := m.Models(context.Background(), "anthropic", "sk-new")
	if err != nil || !strings.Contains(strings.Join(ids, ","), "claude-x") {
		t.Fatalf("models = %v, %v", ids, err)
	}
	if _, err := m.Models(context.Background(), "anthropic", "sk-wrong"); err == nil || strings.Contains(err.Error(), "sk-wrong") {
		t.Fatalf("models with a bad key: %v", err)
	}

	res, err := m.Connect(context.Background(), "anthropic", "sk-new", "claude-x")
	if err != nil || !res.RestartNeeded || !strings.Contains(res.Hint, "LLM_PROVIDER=anthropic") || !strings.Contains(res.Hint, "claude-x") {
		t.Fatalf("connect = %+v, %v", res, err)
	}
	keys, _ := config.ReadAuth(config.UserDir())
	if keys["anthropic"] != "sk-new" {
		t.Fatalf("stored keys = %v", keys)
	}
	if st := m.Status(context.Background()); !st.Providers[1].HasKey {
		t.Fatalf("anthropic not marked as having a key: %+v", st.Providers[1])
	}
}

func TestModelSetupReportsTheActiveProviderAndRefusesToStoreWithoutAUserDir(t *testing.T) {
	setupEnv(t)
	t.Setenv("OPENAI_API_KEY", "sk-env")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	m := newModelSetup(cfg, "gpt-x")
	st := m.Status(context.Background())
	if !st.Configured || st.Provider != "openai" || st.Model != "gpt-x" || !strings.HasPrefix(st.KeySource, "env") || strings.Contains(st.KeySource, "sk-env") {
		t.Fatalf("status = %+v", st)
	}
	t.Setenv(config.NoUserDirEnv, "1")
	m = newModelSetup(cfg, "gpt-x")
	if _, err := m.Connect(context.Background(), "openai", "sk-other", ""); err == nil || !strings.Contains(err.Error(), "environment") {
		t.Fatalf("connect without a user folder: %v", err)
	}
}
