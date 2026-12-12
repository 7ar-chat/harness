package product

import "github.com/7ar-chat/harness/sdk"

// Features are the capabilities of the product's harness, in harness-web and in harness-worker: the coding
// profile, and what the product's own features need on top of it (ask_user and update_plan, published artifacts
// and their workspace checkpoints, thread titles, memory, skills, the browser and roles). The host adds its own
// after them.
func Features() []harness.Feature {
	return append(harness.ProfileCoding(),
		harness.Explore(), harness.Skills(), harness.Plan(), harness.Artifacts(), harness.Workspace(),
		harness.Titles(), harness.Memory(), harness.Browser(), harness.Roles(), harness.Documents())
}
