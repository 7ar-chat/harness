// The first-run wizard: three steps on the Dashboard for someone who has no project yet or whose server has no usable
// model provider. (1) connect a provider: pick one, paste a key, choose a model, the same steps as the terminal's home
// screen; skipped when one is configured or the person may not configure the server. (2) create or import a project,
// through the usual dialogs. (3) run something: the demo (a workflow with a script step and an approval gate, which
// needs no API key) or a session. Dismissing it is remembered with the rest of the onboarding state (this browser and
// the person's server-side preferences).
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Check, FolderPlus, KeyRound, MessagesSquare, PlayCircle, Sparkles, X } from "lucide-react";
import { useState, type ReactNode } from "react";
import { toast } from "sonner";
import { connectProvider, listProviderModels, onboardingKey, seedDemo, useOnboardingStatus, type ConnectResult, type OnboardingStatus, type ProviderSnapshot } from "@/api/onboarding";
import { qk, toastError, useOverview } from "@/api/queries";
import type { Overview } from "@/api/types";
import { useDialogs } from "@/components/app/dialogs";
import { ImportEntry } from "@/components/app/github-import";
import { useTrySample } from "@/components/app/onboarding/sample";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { onboardingAuto, useOnboarding } from "@/lib/onboarding";
import { cn } from "@/lib/utils";

/** Whether the wizard shows: not dismissed, and no project yet or no usable model provider. */
export function useFirstRun(): { show: boolean; pending: boolean; status: OnboardingStatus | null } {
  const overview = useOverview().data;
  const { state, ready } = useOnboarding();
  const auto = onboardingAuto();
  const q = useOnboardingStatus(auto);
  const status = q.data ?? null;
  if (!auto || state.wizardDismissed) return { show: false, pending: false, status };
  if (!ready || !overview || q.isLoading) return { show: false, pending: true, status };
  return { show: needsProject(overview) || needsModel(status), pending: false, status };
}

const needsProject = (o: Overview) => o.projects.length === 0;
const needsModel = (s: OnboardingStatus | null) => !!s?.model && !s.model.configured;

type StepId = "model" | "project" | "run";
interface StepView {
  id: StepId;
  title: string;
  done: boolean;
  note?: string;
}

export function Onboarding({ status }: { status: OnboardingStatus | null }) {
  const overview = useOverview().data;
  const { patch } = useOnboarding();
  const [connected, setConnected] = useState<ConnectResult | null>(null);
  const model = status?.model ?? null;
  const steps: StepView[] = [];
  if (model) {
    const done = model.configured || !!connected;
    steps.push({
      id: "model",
      title: "Connect a model provider",
      done,
      note: done ? undefined : status?.canConfigure ? undefined : "An administrator connects it",
    });
  }
  const projects = overview?.projects.length ?? 0;
  steps.push({ id: "project", title: "Create or import a project", done: projects > 0 });
  steps.push({ id: "run", title: "Run something", done: false });
  const firstOpen = steps.find((s) => !s.done && !s.note)?.id ?? "run";
  const [picked, setPicked] = useState<StepId | null>(null);
  const current = picked ?? firstOpen;
  const next = () => {
    const i = steps.findIndex((s) => s.id === current);
    setPicked(steps[i + 1]?.id ?? current);
  };
  return (
    <section aria-label="Set up 7ar" className="rounded-lg border bg-card text-card-foreground" data-testid="onboarding">
      <div className="flex items-start gap-3 p-4 pb-2">
        <div className="min-w-0 flex-1 space-y-1">
          <h2 className="text-base font-semibold">Welcome: let's get you running</h2>
          <p className="text-sm text-muted-foreground">
            {steps.length} short steps. No API key yet? The demo runs without one.
          </p>
        </div>
        <Button variant="ghost" size="sm" onClick={() => patch({ wizardDismissed: true, welcomed: true })} aria-label="Dismiss setup">
          <X /> Dismiss
        </Button>
      </div>
      <ol className="flex flex-wrap gap-2 px-4 pb-3" aria-label="Setup steps">
        {steps.map((s, i) => (
          <li key={s.id}>
            <button
              type="button"
              onClick={() => setPicked(s.id)}
              aria-current={s.id === current ? "step" : undefined}
              className={cn(
                "flex items-center gap-2 rounded-full border px-3 py-1 text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring",
                s.id === current ? "border-primary bg-primary/10 text-foreground" : "text-muted-foreground hover:bg-accent",
              )}
            >
              <span aria-hidden className={cn("flex size-4 items-center justify-center rounded-full border text-[10px]", s.done ? "border-success bg-success text-white" : "border-muted-foreground/50")}>
                {s.done ? <Check className="size-3" /> : i + 1}
              </span>
              {s.title}
              <span className="sr-only">{s.done ? " (done)" : s.note ? ` (${s.note})` : " (to do)"}</span>
            </button>
          </li>
        ))}
      </ol>
      <div className="border-t p-4">
        {current === "model" && model ? (
          <ModelStep status={status!} connected={connected} onConnected={(r) => (setConnected(r), next())} onSkip={next} />
        ) : current === "project" ? (
          <ProjectStep count={projects} onNext={next} />
        ) : (
          <RunStep status={status} />
        )}
      </div>
    </section>
  );
}

function StepHead({ icon, title, children }: { icon: ReactNode; title: string; children: ReactNode }) {
  return (
    <div className="mb-3 flex items-start gap-3">
      <div className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-accent text-accent-foreground">{icon}</div>
      <div className="space-y-0.5">
        <h3 className="text-sm font-semibold">{title}</h3>
        <p className="text-sm text-muted-foreground">{children}</p>
      </div>
    </div>
  );
}

const keyHint = (p?: ProviderSnapshot) =>
  !p ? "" : p.noKey ? "This provider needs no key." : p.keyFrom ? `A key is set (${p.keyFrom}): leave empty to use it.` : p.hasKey ? "A key is stored: leave empty to keep it." : "";

function ModelStep({ status, connected, onConnected, onSkip }: { status: OnboardingStatus; connected: ConnectResult | null; onConnected: (r: ConnectResult) => void; onSkip: () => void }) {
  const qc = useQueryClient();
  const model = status.model!;
  const providers = model.providers;
  const [provider, setProvider] = useState(providers[0]?.name ?? "");
  const [apiKey, setApiKey] = useState("");
  const [modelId, setModelId] = useState("");
  const [models, setModels] = useState<string[]>([]);
  const [busy, setBusy] = useState<"" | "models" | "connect">("");
  const info = providers.find((p) => p.name === provider);
  const head = (text: ReactNode) => (
    <StepHead icon={<KeyRound className="size-4" />} title="Connect a model provider">
      {text}
    </StepHead>
  );
  if (connected || model.configured) {
    const r = connected ?? { provider: model.provider ?? "", model: model.model, restartNeeded: false };
    return (
      <div>
        {head(
          <>
            Connected: <strong>{r.provider}</strong>
            {r.model ? <> with {r.model}</> : null}.
          </>,
        )}
        {r.restartNeeded ? (
          <p role="status" className="rounded-md bg-warning/10 p-2 text-sm">
            The key is saved. {r.hint ?? "Restart the server to use it."}
          </p>
        ) : null}
        <Button className="mt-3" onClick={onSkip}>
          Next
        </Button>
      </div>
    );
  }
  if (!status.canConfigure) {
    return (
      <div>
        {head("No model provider is connected yet, and an administrator of this server connects it. Until then you can still try the demo: it needs no key.")}
        <Button onClick={onSkip}>Next</Button>
      </div>
    );
  }
  const findModels = async () => {
    setBusy("models");
    try {
      const r = await listProviderModels(provider, apiKey.trim());
      setModels(r.models);
      if (!modelId && r.models[0]) setModelId(r.models[0]);
    } catch (e) {
      toastError(e);
    } finally {
      setBusy("");
    }
  };
  const connect = async () => {
    setBusy("connect");
    try {
      const r = await connectProvider(provider, apiKey.trim(), modelId.trim());
      setApiKey("");
      void qc.invalidateQueries({ queryKey: onboardingKey });
      toast.success(`${r.provider} connected`);
      onConnected(r);
    } catch (e) {
      toastError(e);
    } finally {
      setBusy("");
    }
  };
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        void connect();
      }}
    >
      {head("Pick a provider, paste your API key and choose a model. The key is stored on the server and never shown again.")}
      <div className="space-y-3">
        <div role="radiogroup" aria-label="Provider" className="flex flex-wrap gap-2">
          {providers.map((p) => (
            <button
              key={p.name}
              type="button"
              role="radio"
              aria-checked={p.name === provider}
              onClick={() => (setProvider(p.name), setModels([]), setModelId(""))}
              className={cn(
                "rounded-md border px-3 py-1.5 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring",
                p.name === provider ? "border-primary bg-primary/10" : "hover:bg-accent",
              )}
            >
              {p.name}
            </button>
          ))}
        </div>
        <div className="space-y-1">
          <Label htmlFor="onb-key">API key</Label>
          <Input id="onb-key" type="password" autoComplete="off" value={apiKey} onChange={(e) => setApiKey(e.target.value)} placeholder={info?.noKey ? "not needed" : "paste your key"} />
          {keyHint(info) ? <p className="text-xs text-muted-foreground">{keyHint(info)}</p> : null}
        </div>
        <div className="space-y-1">
          <Label htmlFor="onb-model">Model</Label>
          <div className="flex gap-2">
            <Input id="onb-model" list="onb-models" value={modelId} onChange={(e) => setModelId(e.target.value)} placeholder="the provider's default" />
            <Button type="button" variant="outline" onClick={() => void findModels()} disabled={!provider || busy !== ""}>
              Find models
            </Button>
          </div>
          <datalist id="onb-models">
            {models.map((m) => (
              <option key={m} value={m} />
            ))}
          </datalist>
          {models.length ? <p className="text-xs text-muted-foreground">{models.length} models available with this key.</p> : null}
        </div>
        <div className="flex flex-wrap gap-2">
          <Button type="submit" disabled={!provider || busy !== "" || (!apiKey.trim() && !info?.hasKey && !info?.keyFrom && !info?.noKey)}>
            Connect
          </Button>
          <Button type="button" variant="ghost" onClick={onSkip}>
            Skip for now
          </Button>
        </div>
      </div>
    </form>
  );
}

function ProjectStep({ count, onNext }: { count: number; onNext: () => void }) {
  const { newProject, importGithub } = useDialogs();
  return (
    <div>
      <StepHead icon={<FolderPlus className="size-4" />} title="Create or import a project">
        {count > 0
          ? `You have ${count} ${count === 1 ? "project" : "projects"}. Add another any time from the sidebar.`
          : "A project is a repository your agents work in: its sessions, memory and members are shared with your team."}
      </StepHead>
      <div className="flex flex-wrap gap-2">
        <Button variant={count > 0 ? "outline" : "default"} onClick={newProject}>
          <FolderPlus /> New project
        </Button>
        <ImportEntry onImport={importGithub} />
        <Button variant="ghost" onClick={onNext}>
          {count > 0 ? "Next" : "Skip for now"}
        </Button>
      </div>
    </div>
  );
}

function RunStep({ status }: { status: OnboardingStatus | null }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const { newSession } = useDialogs();
  const sample = useTrySample();
  const [busy, setBusy] = useState(false);
  // the sample's first session asks a model: offered once one is connected (or when the server cannot tell)
  const modelReady = !status?.model || status.model.configured;
  const demo = async () => {
    setBusy(true);
    try {
      const r = await seedDemo(true);
      void qc.invalidateQueries({ queryKey: qk.overview });
      void qc.invalidateQueries({ queryKey: qk.me });
      void qc.invalidateQueries({ queryKey: onboardingKey });
      if (r.reason) toast.message("The demo project is ready", { description: r.reason });
      void navigate({ to: "/p/$projectId", params: { projectId: r.project.id }, search: { tab: "workflows", ...(r.run ? { run: r.run.id } : { wf: r.workflow.id }) } });
    } catch (e) {
      toastError(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div>
      <StepHead icon={<PlayCircle className="size-4" />} title="Run something">
        Watch a workflow run, or chat with an agent.
      </StepHead>
      <div className="grid gap-2 sm:grid-cols-2">
        {status?.demo ? (
          <Button variant="outline" className="h-auto justify-start gap-3 whitespace-normal px-3 py-2 text-left" onClick={() => void demo()} disabled={busy}>
            <PlayCircle className="size-4 shrink-0" />
            <span>
              <span className="block font-medium">Try the demo</span>
              <span className="block text-xs font-normal text-muted-foreground">
                A workflow with a script step and an approval gate for you. Runs without an API key.
                {status.demoRunnable ? null : " This server can set it up; running it needs the agent factory and a sandbox."}
              </span>
            </span>
          </Button>
        ) : null}
        {modelReady ? (
          <Button variant="outline" className="h-auto justify-start gap-3 whitespace-normal px-3 py-2 text-left" onClick={() => void sample.start()} disabled={sample.busy}>
            <Sparkles className="size-4 shrink-0" />
            <span>
              <span className="block font-medium">Try it with a sample</span>
              <span className="block text-xs font-normal text-muted-foreground">A small project and a first session in which an agent edits it.</span>
            </span>
          </Button>
        ) : null}
        <Button variant="outline" className="h-auto justify-start gap-3 whitespace-normal px-3 py-2 text-left" onClick={() => newSession()}>
          <MessagesSquare className="size-4 shrink-0" />
          <span>
            <span className="block font-medium">Start a session</span>
            <span className="block text-xs font-normal text-muted-foreground">Ask an agent to read, change or explain your code. Needs a connected model.</span>
          </span>
        </Button>
      </div>
    </div>
  );
}
