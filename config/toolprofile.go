package config

// ToolProfile adjusts the sandbox tools of the coding profile (profile.go of the harness package).
type ToolProfile struct {
	// AgentTools is AGENT_TOOLS: a comma list over the profile's default sandbox tools.
	// "+name" adds a tool, "-name" removes one (any tool), a bare "name" list replaces
	// the default sandbox tools. "memory" stands for the memory_* tools and their prompt
	// section, "skills" for load_skill and the skills index.
	AgentTools string `env:"AGENT_TOOLS"`
}
