// The session's outcome at a glance, above the transcript: status, files changed (+/-), the linked PR or branch, the last
// command and its exit code, tokens and cost, and how long the last run took. One line on desktop, wrapping on a phone.
import { CircleCheck, Clock, Coins, FileDiff, GitBranch, GitPullRequest, Loader2, SquareTerminal, TriangleAlert } from "lucide-react";
import type { ReactNode } from "react";
import type { ModelInfo, ThreadStatus } from "@/api/types";
import { STATUS_LABEL, StatusDot } from "@/components/app/common";
import type { RunPhase, Usage } from "@/lib/agui";
import { cn } from "@/lib/utils";
import { formatElapsed, plural, type SessionOutcome } from "./outcome";
import { DiffStat, useElapsed } from "./parts";
import { compactUsage, formatUsage } from "./usage";

export interface LinkedPr {
  number?: number;
  url?: string;
  /** The state of the work behind it (the task's state: review, done…). */
  state?: string;
}

export interface OutcomeStripProps {
  status: ThreadStatus;
  running: boolean;
  phase?: RunPhase;
  outcome?: SessionOutcome;
  usage?: Usage;
  model?: ModelInfo;
  branch?: string;
  pr?: LinkedPr;
  /** Opens the list of changed files. */
  onShowChanges?: () => void;
}

function Seg({ children, title, className }: { children: ReactNode; title?: string; className?: string }) {
  return (
    <span className={cn("inline-flex min-w-0 shrink-0 items-center gap-1.5 whitespace-nowrap", className)} title={title}>
      {children}
    </span>
  );
}

/** The thread's status as the strip shows it: a live run wins over a stale thread status. */
export function effectiveStatus(status: ThreadStatus, running: boolean, phase?: RunPhase): ThreadStatus {
  if (status === "waiting_approval" || status === "waiting_input") return status;
  if (running) return "running";
  if (phase === "failed") return "failed";
  return status;
}

export function OutcomeStrip({ status, running, phase, outcome, usage, model, branch, pr, onShowChanges }: OutcomeStripProps) {
  const st = effectiveStatus(status, running, phase);
  const changes = outcome?.changes;
  const cmd = outcome?.lastCommand;
  const started = outcome?.startedAt ? Date.parse(outcome.startedAt) : undefined;
  const live = useElapsed(running, started);
  const elapsed = running ? live : started && outcome?.endedAt ? Date.parse(outcome.endedAt) - started : undefined;
  const tokens = compactUsage(usage, model);
  const label = phase === "cancelled" && !running ? "Cancelled" : STATUS_LABEL[st];
  return (
    <div
      role="group"
      aria-label="Session outcome"
      className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b bg-panel/60 px-3 py-1.5 text-xs text-muted-foreground md:flex-nowrap md:overflow-hidden md:[&>*+*]:border-l md:[&>*+*]:pl-3"
    >
      <Seg className="font-medium text-foreground">
        <StatusDot status={st} className={cn("size-2", st === "running" && "animate-pulse")} />
        {label}
      </Seg>
      {changes?.files.length ? (
        <Seg title={changes.files.map((f) => `${f.path}  +${f.added} −${f.removed}`).join("\n")}>
          <button type="button" onClick={onShowChanges} className="inline-flex items-center gap-1.5 rounded hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" aria-label={`${plural(changes.files.length, "file")} changed, show the changes`}>
            <FileDiff className="size-3.5" />
            <span className="text-foreground">{plural(changes.files.length, "file")}</span>
          </button>
          <DiffStat added={changes.added} removed={changes.removed} className="ml-1.5" />
        </Seg>
      ) : null}
      {pr?.url || pr?.number ? (
        <Seg>
          <GitPullRequest className="size-3.5" />
          {pr.url ? (
            <a href={pr.url} target="_blank" rel="noreferrer" className="text-foreground underline-offset-2 hover:underline">
              {pr.number ? `PR #${pr.number}` : "Pull request"}
            </a>
          ) : (
            <span className="text-foreground">PR #{pr.number}</span>
          )}
          {pr.state ? <span className="rounded-sm bg-muted px-1 text-[10px] font-medium uppercase tracking-wide">{pr.state.replace(/_/g, " ")}</span> : null}
          {branch ? <span className="hidden font-mono lg:inline">{branch}</span> : null}
        </Seg>
      ) : branch ? (
        <Seg title={`Branch ${branch}`}>
          <GitBranch className="size-3.5" />
          <span className="max-w-48 truncate font-mono text-foreground">{branch}</span>
        </Seg>
      ) : null}
      {cmd ? (
        <Seg className="min-w-0 shrink" title={cmd.command}>
          {cmd.running ? <Loader2 className="size-3.5 shrink-0 animate-spin" /> : cmd.failed ? <TriangleAlert className="size-3.5 shrink-0 text-destructive" /> : cmd.exitCode === 0 ? <CircleCheck className="size-3.5 shrink-0 text-success" /> : <SquareTerminal className="size-3.5 shrink-0" />}
          <code className="min-w-0 max-w-56 truncate font-mono">{cmd.command || "command"}</code>
          {cmd.running ? <span>running</span> : cmd.exitCode !== undefined ? <span className={cn("font-mono", cmd.failed ? "text-destructive" : "text-success")}>exit {cmd.exitCode}</span> : cmd.failed ? <span className="text-destructive">failed</span> : null}
        </Seg>
      ) : null}
      {tokens ? (
        <Seg title={formatUsage(usage, model)}>
          <Coins className="size-3.5" />
          <span className="tabular-nums">{tokens}</span>
        </Seg>
      ) : null}
      {elapsed !== undefined && elapsed >= 1000 ? (
        <Seg title={running ? "Time since the run started" : "How long the last run took"}>
          <Clock className="size-3.5" />
          <span className="tabular-nums">{formatElapsed(elapsed)}</span>
        </Seg>
      ) : null}
    </div>
  );
}
