package harness

import "github.com/7ar-chat/harness/features/factory/policy"

// ToolCallRisk is how the factory's autonomy policy reads one tool call, for layers above the facade that judge a call
// the way the policy does (the remote-approval gate of the product decides what may be approved from a chat with it).
type ToolCallRisk struct {
	// Kind is one of "read", "write_workspace", "exec", "net", "git_push", "git_force_push", "merge", "secrets",
	// "destructive", "outside_workspace", "publish" (or "unknown").
	Kind string
	// Paths are the files the call writes (for a read, the file it reads), as the agent wrote them.
	Paths []string
}

// ClassifyToolCall classifies a tool call (its name and JSON arguments) with the factory policy.
func ClassifyToolCall(tool, argsJSON string) ToolCallRisk {
	a := policy.Classify(tool, argsJSON)
	return ToolCallRisk{Kind: a.Kind.String(), Paths: a.Paths}
}

// ProtectedPath reports the first protected-path pattern that p matches, with the rules the policy applies to a task's
// writes (the policy's default protected paths when patterns is nil).
func ProtectedPath(patterns []string, p string) (string, bool) {
	return policy.ProtectedMatch(patterns, p)
}
