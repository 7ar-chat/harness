package harness

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/7ar-chat/harness/coding/sandboxtools"
	"github.com/7ar-chat/harness/config"
	"github.com/7ar-chat/harness/core/sandbox"
	"github.com/7ar-chat/harness/engine/agent"
	"github.com/7ar-chat/harness/engine/runtime"
	"github.com/7ar-chat/harness/engine/tools"
	"github.com/7ar-chat/harness/features/artifacts"
	"github.com/7ar-chat/harness/features/artifacts/workspace"
	"github.com/7ar-chat/harness/features/browsersandbox"
	"github.com/7ar-chat/harness/features/memory"
	"github.com/7ar-chat/harness/features/memory/memorytools"
	"github.com/7ar-chat/harness/features/skills"
	"github.com/7ar-chat/harness/features/skills/skilltools"
	"github.com/7ar-chat/harness/features/titles"
	"github.com/7ar-chat/harness/prompts"
)

// Skills offers the skills (<name>/SKILL.md folders): the load_skill tool, the
// skills index in the prompt, and their installation into sandboxes.
// Options.ExtraSkills and the user directory (SKILLS_DIR) are read; the project skills come from the host with the local backend and from each
// thread's own /workspace with a remote one (skills.LoadSandbox). It publishes Builder.Skills and Builder.Installer.
func Skills() Feature {
	return builtin{FeatureSkills, func(b *Builder) error {
		reg := skills.NewRegistry(nil, b.Store)
		reg.AddFS(skills.SourceExtra, b.Options.ExtraSkills)
		reg.Discover(skillDiscovery(b.Config))
		installer := &skills.Installer{Registry: reg, Shared: b.Infra.Installs, Messages: b.Store,
			SandboxProject: !b.Config.LocalSandbox(), Sandboxes: b.Sandboxes}
		b.Skills, b.Installer = reg, installer

		b.SandboxTools(func(o *sandboxtools.Options) {
			prev := o.OnAcquire
			o.OnAcquire = func(ctx context.Context, rc tools.RunContext, sb sandbox.Sandbox) {
				if prev != nil {
					prev(ctx, rc, sb)
				}
				installer.EnsureRunSkills(ctx, rc, sb)
			}
			o.BeforeCommand = installer.EnsureCommandSkills
			o.OnWrite = installer.NoteContent
			o.AfterFailedCommand = installer.AfterFailedCommand
		})
		b.AddTools(&skilltools.Provider{Registry: reg, Installer: installer, Sandbox: b.Sandboxes})
		b.Section(b.prof.section(skills.LoadSkillTool, installer.PromptSection))
		b.StepNote(agent.StepNote(b.prof.section(skills.LoadSkillTool, installer.StepNote)))
		return nil
	}}
}

// skillDiscovery says which host directories hold skills. Project skills (the
// repository's .har, .agents and .claude folders) and the skills of the user's
// other agent tools are read with the local backend only, where the host
// directories are the user's own; a remote sandbox keeps its files to itself.
func skillDiscovery(cfg *config.Config) skills.DiscoverOptions {
	o := skills.DiscoverOptions{SkillsDir: strings.TrimSpace(cfg.SkillsDir), UserDir: config.UserDir(), NoUserDir: config.NoUserDir()}
	if cfg.LocalSandbox() {
		o.ForeignUserDirs = true
		o.ProjectRoot = cfg.LocalWorkspace
		if o.ProjectRoot == "" && cfg.Layers != nil {
			o.ProjectRoot = cfg.Layers.ProjectRoot
		}
		if o.ProjectRoot == "" {
			o.ProjectRoot, _ = os.Getwd()
		}
	}
	return o
}

// Artifacts tracks the files the agent produces (snapshots on tool results,
// previews, links in answers, image attachments) and purges deleted threads'
// data after HARNESS_PURGE_AFTER_DAYS. Contents go to Options.Blobs (default:
// the Store). It publishes Builder.Artifacts.
func Artifacts() Feature {
	return builtin{FeatureArtifacts, func(b *Builder) error {
		cfg := b.Config
		svc := artifacts.New(b.Store, b.Blobs, b.Sandboxes, artifacts.Options{BlobGCGrace: time.Duration(cfg.BlobGCGraceHours) * time.Hour})
		b.Artifacts = svc
		b.ToolHook(svc)
		b.AddTools(artifacts.PublishTools{Svc: svc, State: b.Options.ThreadState})
		if err := b.SetAnswers(svc); err != nil {
			return err
		}
		if err := b.SetImages(artifacts.Images{Svc: svc, Vision: cfg.SupportsVision}); err != nil {
			return err
		}
		b.OnSandboxCreate(func(ctx context.Context, threadID string, sb sandbox.Sandbox, recreated bool) string {
			if cfg.LocalSandbox() {
				return "" // the host keeps its files; nothing to restore into the user's project
			}
			return svc.RestoreWorkspace(ctx, threadID, sb, recreated)
		})
		b.EndOfRun(artifacts.EndOfRunHook{Svc: svc})
		return b.SetPurger(artifacts.PurgeJob{Svc: svc, After: time.Duration(cfg.PurgeAfterDays) * 24 * time.Hour})
	}}
}

// Workspace checkpoints /workspace in a local Git history before every turn
// (per-file history, diff, restore), archives it after the run, and tells the
// model about it. It requires the Artifacts feature and publishes
// Builder.Workspace.
func Workspace() Feature {
	return builtin{FeatureWorkspace, func(b *Builder) error {
		if err := b.Require(FeatureArtifacts); err != nil {
			return err
		}
		cfg := b.Config
		svc := workspace.New(b.Sandboxes, b.Store, b.Store, b.Artifacts, workspace.Options{
			Disabled: !cfg.WorkspaceCheckpoints || cfg.LocalSandbox(), ArchiveMaxBytes: cfg.GitArchiveMaxBytes,
			MaxFileBytes: cfg.CheckpointMaxFile})
		b.Workspace = svc
		b.PrepareSandbox(func(ctx context.Context, threadID string, sb sandbox.Sandbox, _ bool) string {
			if !cfg.LocalSandbox() {
				svc.OnCreate(ctx, threadID, sb) // the checkpoint history first, then the files
			}
			return ""
		})
		b.SandboxTools(func(o *sandboxtools.Options) {
			prev := o.OnAcquire
			o.OnAcquire = func(ctx context.Context, rc tools.RunContext, sb sandbox.Sandbox) {
				if prev != nil {
					prev(ctx, rc, sb)
				}
				svc.OnAcquire(ctx, rc, sb) // "Before AI turn" checkpoint of a sandbox created mid-run
			}
		})
		b.Section(func(ctx context.Context, in agent.Input) string {
			if svc.PromptSection(ctx, in) == "" {
				return ""
			}
			return prompts.GitCheckpoints
		})
		b.RunStart(svc)
		b.EndOfRun(workspace.EndOfRunHook{Svc: svc})
		return nil
	}}
}

// Titles names new threads from their first exchange.
func Titles() Feature {
	return builtin{FeatureTitles, func(b *Builder) error {
		b.EndOfRun(&titles.Hook{Store: b.Store, Models: b.Models, SupportsReasoning: b.Config.SupportsReasoning})
		return nil
	}}
}

// Memory gives the agent a long-term memory: the memory tools, the memory
// prompt and the recall of relevant entries, and a periodic consolidation job.
// It publishes Builder.Memory.
func Memory() Feature {
	return builtin{FeatureMemory, func(b *Builder) error {
		cfg := b.Config
		svc := memory.New(b.Store, memoryOptions(cfg))
		svc.KeyFor, svc.UserKeyFor, svc.Shared = b.Options.MemoryKey, b.Options.MemoryUserKey, b.Options.MemoryShared
		svc.Messages = b.Store.ListMessages
		b.Memory = svc
		if svc.Options().Extract {
			b.EndOfRun(&memory.Extractor{Svc: svc, Models: b.Models, SupportsReasoning: b.Config.SupportsReasoning})
		}
		b.AddTools(memorytools.New(svc))
		b.Section(b.prof.section("memory_search", memory.PromptSection(svc)))
		b.ContextSection(b.prof.section("memory_search", memory.RecallSection(svc)))
		b.Job(runtime.Job{Name: "memory-consolidation", Every: time.Duration(max(cfg.MemoryConsolidationHours, 0)) * time.Hour,
			Run: memory.Consolidator{Store: b.Store, Retention: time.Duration(max(cfg.MemoryDeletedRetentionDays, 0)) * 24 * time.Hour}.Run})
		return nil
	}}
}

// BrowserServer is the name of the MCP server whose tools drive a web browser.
const BrowserServer = "browser"

// Browser tells the agent how to use the browser tools, when an MCP server named "browser"
// (MCP_SERVERS) is configured. Without it, it contributes nothing.
func Browser() Feature {
	return builtin{FeatureBrowser, func(b *Builder) error {
		if kind := b.Config.BrowserSandboxBackend(); kind != "" {
			backend := b.Options.BrowserBackend
			if backend == nil {
				var err error
				if backend, err = NewSandboxBackend(b.Config.BrowserSandboxConfig()); err != nil {
					return fmt.Errorf("BROWSER_BACKEND=%s: %w", kind, err)
				}
			}
			m := browsersandbox.New(backend)
			m.Idle = time.Duration(b.Config.BrowserIdleMinutes) * time.Minute
			b.BrowserSandboxes = m
			b.BrowserServers = func(ctx context.Context, threadID, login string) ([]config.MCPServer, error) {
				servers, err := m.Servers(ctx, threadID, login)
				out := make([]config.MCPServer, 0, len(servers))
				for _, s := range servers {
					out = append(out, config.MCPServer{Name: BrowserServer, URL: s.URL, Headers: s.Headers,
						Tools: append([]string(nil), config.BrowserTools...), Origin: "BROWSER_BACKEND"})
				}
				return out, err
			}
			b.Section(browserSection)
			return nil
		}
		for _, s := range b.Config.MCPServers {
			if s.Name == BrowserServer {
				b.Section(browserSection)
				return nil
			}
		}
		return nil
	}}
}

// browserSection is the browser rules.
func browserSection(context.Context, agent.Input) string { return prompts.Browser }

// memoryOptions maps the HARNESS_MEMORY_* settings to the memory service's options.
func memoryOptions(cfg *config.Config) memory.Options {
	o := memory.Options{
		WriteMode: cfg.MemoryWriteMode, DeleteMode: cfg.MemoryDeleteMode, DefaultScope: cfg.MemoryDefaultScope,
		EmbeddingBackend: cfg.MemoryEmbeddingBackend, RecallInjection: cfg.MemoryRecallInjection,
		MaxEntries: cfg.MemoryMaxEntries, MaxContentBytes: cfg.MemoryMaxContentBytes,
		Extract: cfg.MemoryExtract, ExtractModel: cfg.MemoryExtractModel, ExtractAutoConfirm: cfg.MemoryExtractAutoConfirm,
	}
	if o.MaxEntries <= 0 {
		o.MaxEntries = -1 // "≤ 0: no limit" is the service's negative value (0 is its default)
	}
	if strings.EqualFold(strings.TrimSpace(cfg.MemoryEmbeddingBackend), "openai") {
		url, key := cfg.MemoryEmbeddingURL, cfg.MemoryEmbeddingKey
		if url == "" {
			url = cfg.LLMBaseURL
		}
		if key == "" {
			key = cfg.LLMAPIKey
		}
		o.Embedder = &memory.OpenAIEmbedder{BaseURL: url, APIKey: key, ModelName: cfg.MemoryEmbeddingModel}
	}
	return o
}
