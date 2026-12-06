package harness

import (
	"io/fs"

	"net/http"

	"github.com/7ar-chat/harness/core/store"
	mcptools "github.com/7ar-chat/harness/features/mcp"
	"github.com/7ar-chat/harness/features/skills"
)

// The skill registry types and the SSRF-safe HTTP transport, for layers above the facade (the product's skill
// connections read the trusted skills' declarations and make the requests of their API tools).
type (
	// SkillRegistry lists and loads skills.
	SkillRegistry = skills.Registry
	// Skill is one listed skill.
	Skill = skills.Skill
	// SkillFile is one file of a skill package.
	SkillFile = skills.File
)

// NewSkillRegistry returns a registry over the built-in skills fsys and an optional store of installed ones.
func NewSkillRegistry(builtin fs.FS, st store.SkillStore) *SkillRegistry {
	return skills.NewRegistry(builtin, st)
}

// SafeTransport is the HTTP transport that refuses loopback, private and metadata addresses.
func SafeTransport() *http.Transport { return mcptools.SafeTransport() }
