package config

import (
	"fmt"
	"slices"
	"strings"
)

// ProfileAndEfforts is the profile and the reasoning efforts per model.
type ProfileAndEfforts struct {
	// AgentProfile is AGENT_PROFILE: "coding", the one profile (also when unset).
	AgentProfile string `env:"AGENT_PROFILE"`
	// LLMReasoningEffortsRaw is LLM_REASONING_EFFORTS: "model=effort|effort…,…",
	// the reasoningEffort values a model accepts (GPT-5.x from 5.1: no
	// "minimal"; "none" and "xhigh" exist). Reasoning models not listed accept
	// DefaultReasoningEfforts.
	LLMReasoningEffortsRaw string `env:"LLM_REASONING_EFFORTS" envDefault:"gpt-5.6-sol=none|low|medium|high|xhigh,gpt-5.6-terra=none|low|medium|high|xhigh"`
	LLMReasoningEfforts    map[string][]string
}

// DefaultReasoningEfforts are accepted by reasoning models missing from LLM_REASONING_EFFORTS.
var DefaultReasoningEfforts = []string{"minimal", "low", "medium", "high"}

// effortScale orders every known effort, lowest first (nearest-effort mapping).
var effortScale = []string{"none", "minimal", "low", "medium", "high", "xhigh"}

func (c *Config) normalizeEfforts() error {
	switch strings.ToLower(strings.TrimSpace(c.AgentProfile)) {
	case "", "coding":
	default:
		return fmt.Errorf("AGENT_PROFILE must be coding or unset, got %q", c.AgentProfile)
	}
	c.LLMReasoningEfforts = map[string][]string{}
	for _, entry := range trimAll(strings.Split(c.LLMReasoningEffortsRaw, ",")) {
		model, list, ok := strings.Cut(entry, "=")
		model = strings.TrimSpace(model)
		efforts := trimAll(strings.Split(list, "|"))
		if !ok || model == "" || len(efforts) == 0 {
			return fmt.Errorf("LLM_REASONING_EFFORTS: %q is not model=effort|effort…", entry)
		}
		for _, e := range efforts {
			if !slices.Contains(effortScale, e) {
				return fmt.Errorf("LLM_REASONING_EFFORTS: %q: effort %q must be one of %s", entry, e, strings.Join(effortScale, ", "))
			}
		}
		c.LLMReasoningEfforts[model] = efforts
	}
	return nil
}

// ReasoningEffortsOf lists the reasoningEffort values a model accepts (nil: none, not a reasoning model).
func (c *Config) ReasoningEffortsOf(model string) []string {
	if !c.SupportsReasoning(model) {
		return nil
	}
	if list, ok := c.LLMReasoningEfforts[model]; ok {
		return list
	}
	return DefaultReasoningEfforts
}

// EffortAllowed reports whether a run may ask model for effort ("" always may).
func (c *Config) EffortAllowed(model, effort string) bool {
	if effort == "" {
		return true
	}
	return slices.Contains(c.ReasoningEffortsOf(model), effort)
}

// UnsupportedEffort reports a run effort a reasoning model does not accept
// (non-reasoning models ignore efforts: never unsupported).
func (c *Config) UnsupportedEffort(model, effort string) bool {
	return effort != "" && c.SupportsReasoning(model) && !c.EffortAllowed(model, effort)
}

// EffortFor is the effort actually sent for a run's effort: itself when the
// model accepts it, else the nearest accepted one (a tie goes to the higher
// effort; e.g. "minimal" becomes "low" on GPT-5.6), "" for other models.
func (c *Config) EffortFor(model, effort string) string {
	list := c.ReasoningEffortsOf(model)
	if effort == "" || len(list) == 0 || slices.Contains(list, effort) {
		if len(list) == 0 {
			return ""
		}
		return effort
	}
	at := slices.Index(effortScale, effort)
	if at < 0 {
		return ""
	}
	best, dist := "", len(effortScale)
	for _, e := range list {
		d := slices.Index(effortScale, e) - at
		if d < 0 {
			d = -d*2 + 1 // lower efforts lose ties
		} else {
			d *= 2
		}
		if d < dist {
			best, dist = e, d
		}
	}
	return best
}
