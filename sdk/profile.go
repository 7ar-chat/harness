package harness

import (
	"context"
	"slices"
	"strings"

	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/engine/tools"
	"github.com/7ar-chat/harness/features/memory/memorytools"
)

// sandboxToolNames are the tools of the Sandbox feature, which the profile governs. The tools of every other
// feature (and MCP and host tools) are offered because their feature was composed, unless AGENT_TOOLS removes them.
var sandboxToolNames = []string{"execute_command", "job_output", "job_kill", "read_file", "view_file",
	"search_files", "write_file", "edit_file", "list_files"}

// defaultTools are the sandbox tools of the coding profile; the job tools go with execute_command's background runs.
var defaultTools = []string{"execute_command", "job_output", "job_kill", "read_file", "edit_file"}

// readOnlyRunTools are added to a plan run (a read-only role, say): it cannot run commands, so it searches and lists
// with these.
var readOnlyRunTools = []string{"search_files", "list_files"}

// toolGroups are the AGENT_TOOLS names standing for several tools.
var toolGroups = map[string][]string{"memory": memorytools.Names, "skills": {"load_skill"}}

// profile decides which sandbox tools a run is offered, and applies AGENT_TOOLS.
type profile struct {
	active  bool // false (no ToolProfile feature): nothing is filtered
	allow   map[string]bool
	removed map[string]bool
	store   store.Store
}

func newProfile(cfg *config.Config, st store.Store) *profile {
	p := &profile{active: true, store: st, allow: map[string]bool{}, removed: map[string]bool{}}
	var bare, add []string
	for _, tok := range strings.Split(cfg.AgentTools, ",") {
		tok = strings.TrimSpace(tok)
		switch {
		case tok == "":
		case tok[0] == '+':
			add = append(add, expand(tok[1:])...)
		case tok[0] == '-':
			for _, n := range expand(tok[1:]) {
				p.removed[n] = true
			}
		default:
			bare = append(bare, expand(tok)...)
		}
	}
	if len(bare) == 0 {
		bare = defaultTools
	}
	for _, n := range append(add, bare...) {
		p.allow[n] = true
	}
	return p
}

func expand(name string) []string {
	if g, ok := toolGroups[name]; ok {
		return g
	}
	return []string{name}
}

func (p *profile) allowTool(ctx context.Context, rc tools.RunContext, name string) bool {
	switch {
	case p.removed[name]:
		return false
	case !slices.Contains(sandboxToolNames, name), p.allow[name]:
		return true
	case slices.Contains(readOnlyRunTools, name):
		run, err := p.store.GetRun(ctx, rc.RunID)
		return err == nil && run.Mode == store.ModePlan
	}
	return false
}

// Wrap applies the profile to the tool providers.
func (p *profile) Wrap(inner tools.Provider) tools.Provider {
	if !p.active {
		return inner
	}
	return tools.Filter{Inner: inner, Allow: p.allowTool}
}

// section drops a prompt section when AGENT_TOOLS removed the tool it is about.
func (p *profile) section(tool string, s agent.PromptSection) agent.PromptSection {
	return func(ctx context.Context, in agent.Input) string {
		if p.removed[tool] {
			return ""
		}
		return s(ctx, in)
	}
}
