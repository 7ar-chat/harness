package harness

// ProfileCoding is the one built-in profile, a coding agent with small requests: the shell, read_file and
// edit_file in a sandbox with syntax checks of written files, the project's instructions, MCP when configured
// and the permission layer. A host that wants more composes it with more features:
//
//	features := append(harness.ProfileCoding(), harness.Plan(), harness.Artifacts(), harness.Memory())
func ProfileCoding() []Feature {
	return []Feature{Sandbox(), Codecheck(), MCP(), ProjectDocs(), ToolProfile(), Permissions()}
}
