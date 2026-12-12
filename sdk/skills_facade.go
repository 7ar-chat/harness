package harness

import (
	"net/http"

	"github.com/7ar-chat/harness/adapters/safenet"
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

// SafeTransport is the HTTP transport that refuses loopback, private and metadata addresses.
func SafeTransport() *http.Transport { return safenet.SafeTransport() }
