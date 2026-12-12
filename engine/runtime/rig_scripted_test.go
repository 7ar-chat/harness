package runtime_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/7ar-chat/harness/adapters/redisx"
	"github.com/7ar-chat/harness/ai/llm/llmtest"
	"github.com/7ar-chat/harness/coding/sandboxtools"
	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/core/sandbox/sandboxtest"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/engine/runtime"
	"github.com/7ar-chat/harness/engine/tools"
	"github.com/7ar-chat/harness/features/artifacts"
	"github.com/7ar-chat/harness/features/memory/memorytools"
	"github.com/7ar-chat/harness/features/plan"
	"github.com/7ar-chat/harness/features/skills"
	"github.com/7ar-chat/harness/features/skills/skilltools"
)

// scriptedRig wires artifacts, skills and attachments like cmd/work/main.go.
type scriptedRig struct {
	*rig
	arts *artifacts.Service
	reg  *skills.Registry
	inst *skills.Installer
}

func newScriptedRig(t *testing.T, vision bool, turns ...llmtest.Turn) *scriptedRig {
	t.Helper()
	return newScriptedRigWith(t, os.DirFS(filepath.Join("..", "..", "features", "skills", "testdata", "builtin")), vision, turns...)
}

// newScriptedRigWith is newScriptedRig with the built-in skills of builtin .
func newScriptedRigWith(t *testing.T, builtin fs.FS, vision bool, turns ...llmtest.Turn) *scriptedRig {
	t.Helper()
	r := newRig(t, turns...)
	v := &scriptedRig{rig: r}
	r.backend.OnCreate = func(sb *sandboxtest.Sandbox) { sb.SetExec(sandboxtest.FindExec(sb, nil)) }
	v.arts = artifacts.New(r.st, artifacts.PGBlobs{S: r.st}, nil, artifacts.Options{})
	v.reg = skills.NewRegistry(builtin, r.st)
	v.inst = &skills.Installer{Registry: v.reg, Shared: redisx.NewSkillInstalls(r.rdb)}
	h := &r.agent.Harness
	h.Sections = append([]agent.PromptSection{v.reg.PromptSection, artifacts.PromptSection}, h.Sections...)
	h.ToolHooks = []agent.ToolHook{v.arts}
	h.Answers = v.arts
	h.Images = artifacts.Images{Svc: v.arts, Vision: func(m string) bool { return vision }}
	v.wire()
	// Like the product: the end-of-run snapshot first.
	r.opts.Hooks = append([]runtime.Hook{artifacts.EndOfRunHook{Svc: v.arts}}, r.opts.Hooks...)
	return v
}

// wire (re)creates the sandbox manager and the tools, like a runtime process start.
func (v *scriptedRig) wire() {
	v.mgr = sandbox.NewManager(v.backend, v.st, redisx.NewCoordinator(v.rdb), sandbox.ManagerOptions{MaxPerUser: 5, Timeout: time.Hour,
		OnCreate: func(ctx context.Context, threadID string, sb sandbox.Sandbox, recreated bool) string {
			return v.arts.RestoreWorkspace(ctx, threadID, sb, recreated)
		}})
	v.arts.Sandbox = v.mgr
	v.inst = &skills.Installer{Registry: v.reg, Shared: redisx.NewSkillInstalls(v.rdb), Messages: v.st}
	v.agent.Tools = tools.NewRegistry(
		sandboxtools.New(v.mgr, sandboxtools.Options{CommandTimeout: 5 * time.Second, MaxSandboxesPerUser: 5, OnAcquire: v.inst.EnsureRunSkills,
			BeforeCommand: v.inst.EnsureCommandSkills, OnWrite: v.inst.NoteContent, AfterFailedCommand: v.inst.AfterFailedCommand}),
		&skilltools.Provider{Registry: v.reg, Installer: v.inst, Sandbox: v.mgr},
		harnesstools.New(v.st),
		memorytools.New(v.mem),
	)
	v.rt = nil
}

// sandbox returns the thread's (single) sandbox created during the run.
func (v *scriptedRig) sandbox() *sandboxtest.Sandbox {
	v.t.Helper()
	created := v.backend.Created()
	if len(created) == 0 {
		v.t.Fatal("no sandbox created")
	}
	return created[len(created)-1]
}

// lastAnswer is the thread's last assistant message without tool calls.
func lastAnswer(t *testing.T, r *scriptedRig, threadID string) *store.Message {
	t.Helper()
	msgs := r.messages(threadID)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == store.RoleAssistant && len(msgs[i].ToolCalls) == 0 {
			return msgs[i]
		}
	}
	t.Fatal("no answer")
	return nil
}
