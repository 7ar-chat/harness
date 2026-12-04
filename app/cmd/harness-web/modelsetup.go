package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"

	"github.com/7ar-chat/harness/ai/llm"
	"github.com/7ar-chat/harness/app/product"
	"github.com/7ar-chat/harness/config"
)

// modelSetup is the web's view of the model provider (product.ModelSetup), over the same configuration files as
// the terminal's /connect: keys go to auth.json in the user folder. The running server's configuration is fixed
// once it starts, so a connected provider is used after a restart.
type modelSetup struct {
	cfg   *config.Config
	model string
	// home is where auth.json is read and written (config.UserDir(): "" when the server reads no user folder);
	// discover lists a provider's models.
	home     string
	discover func(ctx context.Context, o llm.Options) ([]string, error)
}

func newModelSetup(cfg *config.Config, model string) *modelSetup {
	return &modelSetup{cfg: cfg, model: model, home: config.UserDir(),
		discover: func(ctx context.Context, o llm.Options) ([]string, error) {
			return llm.Discover(ctx, http.DefaultClient, o)
		}}
}

var _ product.ModelSetup = (*modelSetup)(nil)

func (m *modelSetup) Status(context.Context) product.ModelStatus {
	st := product.ModelStatus{Configured: m.cfg.RequireLLMKey() == nil, Providers: m.providers()}
	if st.Configured {
		st.Provider, st.Model, st.KeySource = m.cfg.LLMProviderName, m.model, m.cfg.LLMKeySource
	}
	return st
}

// providers are the built-in types and the named providers of the configuration, each with where its key comes from.
func (m *modelSetup) providers() []product.ProviderSnapshot {
	names := []string{"openai", "anthropic"}
	var named []string
	for n := range m.cfg.Providers {
		if !slices.Contains(names, n) {
			named = append(named, n)
		}
	}
	sort.Strings(named)
	keys, _ := config.ReadAuth(m.home)
	out := make([]product.ProviderSnapshot, 0, len(names)+len(named))
	for _, n := range append(names, named...) {
		p := product.ProviderSnapshot{Name: n, BaseURL: m.cfg.Providers[n].BaseURL}
		if c, err := config.LoadWith(config.LoadOptions{Provider: n}); err == nil {
			if p.BaseURL == "" {
				p.BaseURL = c.LLMBaseURL
			}
			switch {
			case c.LLMAPIKey != "" && c.LLMKeySource != "auth.json":
				p.KeyFrom = c.LLMKeySource
			case c.LLMAPIKey == "" && c.RequireLLMKey() == nil:
				p.NoKey = true
			}
		}
		_, p.HasKey = keys[n]
		out = append(out, p)
	}
	return out
}

func (m *modelSetup) load(provider string) (*config.Config, error) {
	if !config.ValidProviderName(provider) {
		return nil, fmt.Errorf("%q is not a provider name", provider)
	}
	return config.LoadWith(config.LoadOptions{Provider: provider})
}

// Models lists the models the configuration names for provider, then the ones the provider reports for the key.
func (m *modelSetup) Models(ctx context.Context, provider, apiKey string) ([]string, error) {
	cfg, err := m.load(provider)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		cfg.LLMAPIKey = apiKey
	}
	ids := slices.Clone(cfg.LLMModels)
	found, err := m.discover(ctx, llm.Options{Provider: cfg.LLMProvider, BaseURL: cfg.LLMBaseURL, APIKey: cfg.LLMAPIKey})
	for _, id := range found {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if err != nil {
		return ids, errors.New("the provider did not answer with its models (check the key)")
	}
	return ids, nil
}

// Connect stores the key (when one is given) through the code path of `harness auth login` and checks the provider
// then has a usable one.
func (m *modelSetup) Connect(_ context.Context, provider, apiKey, model string) (product.ConnectResult, error) {
	if _, err := m.load(provider); err != nil {
		return product.ConnectResult{}, err
	}
	if apiKey != "" {
		if m.home == "" {
			return product.ConnectResult{}, errors.New("this server reads no user folder (HARNESS_NO_USER_DIR or no home): set the key in its environment instead")
		}
		if err := config.SetAuthKey(m.home, provider, apiKey); err != nil {
			return product.ConnectResult{}, errors.New("could not store the key")
		}
	}
	cfg, err := m.load(provider)
	if err != nil {
		return product.ConnectResult{}, err
	}
	if err := cfg.RequireLLMKey(); err != nil {
		return product.ConnectResult{}, fmt.Errorf("%s has no API key yet: paste one", provider)
	}
	if model == "" {
		model = cfg.LLMDefaultModel
	}
	hint := "Restart the server with LLM_PROVIDER=" + provider
	if model != "" {
		hint += " LLM_DEFAULT_MODEL=" + model
	}
	return product.ConnectResult{Provider: provider, Model: model, RestartNeeded: true, Hint: hint + " to use it."}, nil
}
