// Renderers for message parts: markdown text, thinking, tool cards (with diffs and sub-agents).
import { useAuiState } from "@assistant-ui/react";
import type { ReasoningMessagePartComponent, TextMessagePartComponent, ToolCallMessagePartComponent } from "@assistant-ui/react";
import { MarkdownTextPrimitive } from "@assistant-ui/react-markdown";
import { Link } from "@tanstack/react-router";
import { Bot, Brain, Check, ChevronRight, FilePen, FileSearch, FileText, FolderTree, Loader2, Search, SquareTerminal, TriangleAlert, Wrench, X } from "lucide-react";
import { createContext, lazy, Suspense, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import remarkGfm from "remark-gfm";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { parseArgs, summarizeArgs, type SubagentState } from "@/lib/agui";
import { cn } from "@/lib/utils";
import { aggregateChanges, commandResult, fileEditOf, formatElapsed, plural, tail, toolKind } from "./outcome";
import { isWorkTool } from "./work";
import { WorkToolRow } from "./WorkCards";

const DiffBlock = lazy(() => import("./DiffBlock").then((m) => ({ default: m.DiffBlock })));

const remarkPlugins = [remarkGfm];
export const MarkdownText: TextMessagePartComponent = () => <MarkdownTextPrimitive remarkPlugins={remarkPlugins} className="md" smooth={false} />;
export const PlainText: TextMessagePartComponent = ({ text }) => <p className="whitespace-pre-wrap break-words text-sm">{text}</p>;

export const Reasoning: ReasoningMessagePartComponent = ({ text, status }) => {
  const running = status.type === "running";
  return (
    <Collapsible className="my-1">
      <CollapsibleTrigger className="group flex w-full items-center gap-2 rounded-md px-2 py-0.5 text-left text-[11px] text-muted-foreground hover:bg-muted/60 hover:text-foreground">
        <ChevronRight className="size-3 transition-transform group-data-[state=open]:rotate-90" />
        {running ? <Loader2 className="size-3 animate-spin" /> : <Brain className="size-3" />}
        {running ? "Thinking…" : "Thought"}
      </CollapsibleTrigger>
      <CollapsibleContent>
        <p className="ml-3.5 whitespace-pre-wrap border-l py-1 pl-3 text-xs leading-relaxed text-muted-foreground">{text}</p>
      </CollapsibleContent>
    </Collapsible>
  );
};

export interface ToolArtifact {
  output?: string;
  ended?: boolean;
  sub?: SubagentState;
}
const clip = (s: string, n = 4000) => (s.length > n ? `${s.slice(0, n)}\n… (${s.length - n} more characters)` : s);

function SubagentCard({ sub }: { sub: SubagentState }) {
  return (
    <div className="ml-2 space-y-1 border-l-2 pl-3 text-xs">
      <div className="flex items-center gap-1.5 font-medium">
        <Bot className="size-3" />
        {sub.agent || "sub-agent"}
        {sub.model ? <span className="font-normal text-muted-foreground">{sub.model}</span> : null}
        <span className="font-normal text-muted-foreground">
          {sub.done ? "done" : `step ${sub.step}`}
        </span>
        {!sub.done ? <Loader2 className="size-3 animate-spin" /> : null}
      </div>
      {sub.tools.map((t, i) => (
        <div key={i} className="flex items-center gap-1.5 text-muted-foreground">
          {t.isError ? <X className="size-3 text-destructive" /> : t.result !== undefined ? <Check className="size-3" /> : <Loader2 className="size-3 animate-spin" />}
          <code>{t.name}</code>
          {t.args && typeof t.args === "object" ? <span className="truncate">{summarizeArgs(t.args as Record<string, unknown>)}</span> : null}
        </div>
      ))}
      {sub.text ? <p className="whitespace-pre-wrap text-muted-foreground">{clip(sub.text, 800)}</p> : null}
    </div>
  );
}

function Pre({ children, className }: { children: ReactNode; className?: string }) {
  return <pre className={cn("max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-md bg-muted/70 p-2 font-mono text-[11px] leading-relaxed", className)}>{children}</pre>;
}

/** Milliseconds since `since` (or since `active` turned on) while `active`, ticking every second; 0 once inactive. */
export function useElapsed(active: boolean, since?: number): number {
  const [start, setStart] = useState(() => Date.now());
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const t0 = Date.now();
    setStart(t0);
    setNow(t0);
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [active]);
  return active ? Math.max(0, now - (since ?? start)) : 0;
}

/** "+12 −3" in the diff colours; nothing for an empty change. */
export function DiffStat({ added, removed, className }: { added: number; removed: number; className?: string }) {
  if (!added && !removed) return null;
  return (
    <span className={cn("shrink-0 font-mono tabular-nums", className)} aria-label={`${plural(added, "line")} added, ${plural(removed, "line")} removed`}>
      <span className="text-success">+{added}</span> <span className="text-destructive">−{removed}</span>
    </span>
  );
}

const basename = (p: string) => p.slice(p.lastIndexOf("/") + 1) || p;
const dirname = (p: string) => (p.includes("/") ? p.slice(0, p.lastIndexOf("/") + 1) : "");

export function PathLabel({ path }: { path: string }) {
  return (
    <span className="min-w-0 truncate font-mono" title={path}>
      <span className="text-muted-foreground">{dirname(path).replace(/^\/workspace\//, "")}</span>
      <span className="text-foreground">{basename(path)}</span>
    </span>
  );
}

interface ToolRowProps {
  toolName: string;
  argsText?: string;
  result?: unknown;
  isError?: boolean;
  artifact?: unknown;
}

const resultText = (result: unknown) => (typeof result === "string" ? result : result === undefined ? "" : JSON.stringify(result));
const chevron = <ChevronRight className="size-3 shrink-0 text-muted-foreground transition-transform group-data-[state=open]:rotate-90" />;
const rowTrigger = "group flex w-full min-w-0 items-center gap-2 rounded-md px-2 py-1 text-left text-xs hover:bg-muted/60";

/** A shell command: `$ cmd`, a spinner and elapsed time while it runs, its exit code after; a failure is tinted and opens on the tail of its output. */
function CommandRow({ argsText, result, isError, artifact }: ToolRowProps) {
  const art = (artifact ?? {}) as ToolArtifact;
  const msgRunning = useAuiState((s) => s.message.status?.type === "running");
  const args = parseArgs(argsText ?? "");
  const command = typeof args.command === "string" ? args.command : typeof args.cmd === "string" ? args.cmd : summarizeArgs(args);
  const res = resultText(result);
  const r = commandResult(res);
  const running = result === undefined && !isError && msgRunning;
  const failed = !!isError || (r.exitCode !== undefined && r.exitCode !== 0);
  const elapsed = useElapsed(running);
  const [picked, setOpen] = useState<boolean>();
  const [full, setFull] = useState(false);
  const open = picked ?? failed;
  const output = r.text || art.output || "";
  const shown = failed && !full ? tail(output) : clip(output);
  return (
    <Collapsible open={open} onOpenChange={setOpen} data-kind="command" data-failed={failed || undefined} className={cn("rounded-md", failed && "border border-destructive/30 bg-destructive/5")}>
      <CollapsibleTrigger className={rowTrigger}>
        {chevron}
        {running ? <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" /> : failed ? <TriangleAlert className="size-3.5 shrink-0 text-destructive" /> : <SquareTerminal className="size-3.5 shrink-0 text-muted-foreground" />}
        <code className={cn("min-w-0 truncate font-mono", failed ? "text-destructive" : "text-foreground")}>
          <span className="select-none text-muted-foreground">$ </span>
          {command || "command"}
        </code>
        <span className="ml-auto shrink-0 pl-2 font-mono text-[11px] tabular-nums">
          {running ? (
            elapsed >= 2000 ? <span className="text-muted-foreground">{formatElapsed(elapsed)}</span> : null
          ) : r.exitCode !== undefined ? (
            <span className={failed ? "text-destructive" : "text-muted-foreground"}>exit {r.exitCode}</span>
          ) : isError ? (
            <span className="text-destructive">error</span>
          ) : null}
        </span>
      </CollapsibleTrigger>
      <CollapsibleContent className="space-y-1 px-2 pb-2">
        {output ? <Pre className={failed ? "bg-background/60 text-destructive" : undefined}>{shown}</Pre> : !running ? <p className="px-1 text-[11px] text-muted-foreground">No output.</p> : null}
        {failed && output && shown !== output ? (
          <button type="button" className="px-1 text-[11px] text-muted-foreground underline-offset-2 hover:underline" onClick={() => setFull(!full)}>
            {full ? "Show the last lines" : "Show the full output"}
          </button>
        ) : null}
      </CollapsibleContent>
    </Collapsible>
  );
}

/** A file edit or write: the path and `+N −M` in the row, the diff when opened. */
function EditRow({ toolName, argsText, result, isError }: ToolRowProps) {
  const msgRunning = useAuiState((s) => s.message.status?.type === "running");
  const e = fileEditOf(toolName, argsText ?? "");
  const running = result === undefined && !isError && msgRunning;
  const [open, setOpen] = useState(false);
  const res = resultText(result);
  const path = e?.path || summarizeArgs(parseArgs(argsText ?? ""));
  return (
    <Collapsible open={open} onOpenChange={setOpen} data-kind="edit" className={cn("rounded-md", isError && "border border-destructive/30 bg-destructive/5")}>
      <CollapsibleTrigger className={rowTrigger}>
        {chevron}
        {running ? <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" /> : isError ? <TriangleAlert className="size-3.5 shrink-0 text-destructive" /> : <FilePen className="size-3.5 shrink-0 text-muted-foreground" />}
        <span className={cn("shrink-0 font-medium", isError && "text-destructive")}>{toolName === "write_file" ? "Wrote" : "Edited"}</span>
        <PathLabel path={path} />
        {e && !isError ? <DiffStat added={e.added} removed={e.removed} className="ml-auto pl-2 text-[11px]" /> : null}
      </CollapsibleTrigger>
      <CollapsibleContent className="space-y-2 px-2 pb-2">
        {e ? (
          <Suspense fallback={<Pre>Loading diff…</Pre>}>
            <DiffBlock path={e.path} oldText={e.oldText} newText={e.newText} />
          </Suspense>
        ) : argsText && argsText !== "{}" ? (
          <Pre>{clip(argsText, 2000)}</Pre>
        ) : null}
        {/* what the tool answered (bytes written, a warning, the error): the diff alone does not say whether or how it landed */}
        {res ? <Pre className={isError ? "text-destructive" : "text-muted-foreground"}>{clip(res)}</Pre> : null}
      </CollapsibleContent>
    </Collapsible>
  );
}

const READ_VERB: Record<string, string> = { read_file: "Read", view_file: "Viewed", list_files: "Listed", ls: "Listed", search_files: "Searched", grep: "Searched", glob: "Searched", search: "Searched", find_files: "Searched" };
const isSearch = (name: string) => READ_VERB[name] === "Searched";

/** A read, listing or search: small and muted, it is context gathering rather than an outcome. */
function ReadRow({ toolName, argsText, result, isError }: ToolRowProps) {
  const [open, setOpen] = useState(false);
  const args = parseArgs(argsText ?? "");
  const res = resultText(result);
  const Icon = isSearch(toolName) ? Search : toolName === "list_files" || toolName === "ls" ? FolderTree : FileText;
  return (
    <Collapsible open={open} onOpenChange={setOpen} data-kind="read">
      <CollapsibleTrigger className={cn(rowTrigger, "py-0.5 text-[11px] text-muted-foreground hover:text-foreground", isError && "text-destructive")}>
        {chevron}
        <Icon className="size-3 shrink-0" />
        <span className="shrink-0">{READ_VERB[toolName] ?? toolName}</span>
        <span className="min-w-0 truncate font-mono">{summarizeArgs(args)}</span>
      </CollapsibleTrigger>
      <CollapsibleContent className="px-2 pb-1.5">{res ? <Pre className={isError ? "text-destructive" : "text-muted-foreground"}>{clip(res)}</Pre> : null}</CollapsibleContent>
    </Collapsible>
  );
}

/** Any other tool: name and a one-line summary of its input; sub-agents show their progress under it. */
function OtherRow({ toolName, argsText, result, isError, artifact }: ToolRowProps) {
  const art = (artifact ?? {}) as ToolArtifact;
  const msgRunning = useAuiState((s) => s.message.status?.type === "running");
  const args = parseArgs(argsText ?? "");
  const running = result === undefined && !isError && msgRunning;
  const [open, setOpen] = useState(false);
  const res = resultText(result);
  return (
    <Collapsible open={open} onOpenChange={setOpen} data-kind="other" className={cn("rounded-md", isError && "border border-destructive/30 bg-destructive/5")}>
      <CollapsibleTrigger className={rowTrigger}>
        {chevron}
        {running ? <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" /> : isError ? <TriangleAlert className="size-3.5 shrink-0 text-destructive" /> : <Wrench className="size-3.5 shrink-0 text-muted-foreground" />}
        <span className={cn("shrink-0 font-medium", isError && "text-destructive")}>{toolName}</span>
        <span className="min-w-0 truncate text-muted-foreground">{summarizeArgs(args)}</span>
      </CollapsibleTrigger>
      {art.sub ? (
        <div className="px-3 pb-2">
          <SubagentCard sub={art.sub} />
        </div>
      ) : null}
      <CollapsibleContent className="space-y-2 px-2 pb-2">
        {argsText && argsText !== "{}" ? <Pre>{clip(argsText, 2000)}</Pre> : null}
        {art.output && !res ? <Pre>{clip(art.output)}</Pre> : null}
        {res ? <Pre className={isError ? "text-destructive" : undefined}>{clip(res)}</Pre> : null}
      </CollapsibleContent>
    </Collapsible>
  );
}

export function ToolRow(p: ToolRowProps) {
  if (isWorkTool(p.toolName)) return <WorkToolRow {...p} />;
  switch (toolKind(p.toolName)) {
    case "command":
      return <CommandRow {...p} />;
    case "edit":
      return <EditRow {...p} />;
    case "read":
      return <ReadRow {...p} />;
    default:
      return <OtherRow {...p} />;
  }
}

export const ToolCard: ToolCallMessagePartComponent = ({ toolName, argsText, result, isError, artifact }) => <ToolRow toolName={toolName} argsText={argsText} result={result} isError={isError} artifact={artifact} />;

/** "Read 3 files", "Read 2 files, 1 search", "Searched 2 times". */
export function readsLabel(names: string[]): string {
  const searches = names.filter(isSearch).length;
  const lists = names.filter((n) => n === "list_files" || n === "ls").length;
  const files = names.length - searches - lists;
  const out: string[] = [];
  if (files) out.push(`Read ${plural(files, "file")}`);
  if (lists) out.push(`${out.length ? "listed" : "Listed"} ${plural(lists, "folder")}`);
  if (searches) out.push(out.length ? plural(searches, "search", "searches") : `Searched ${searches === 1 ? "once" : `${searches} times`}`);
  return out.join(", ");
}

/** A run of consecutive reads, folded into one muted "Read 5 files" row that opens on the individual reads. */
function ReadCluster({ parts }: { parts: ToolRowProps[] }) {
  const [open, setOpen] = useState(false);
  const failed = parts.some((p) => p.isError);
  return (
    <Collapsible open={open} onOpenChange={setOpen} data-kind="reads">
      <CollapsibleTrigger className={cn(rowTrigger, "py-0.5 text-[11px] text-muted-foreground hover:text-foreground")}>
        {chevron}
        <FileSearch className="size-3 shrink-0" />
        <span className="truncate">{readsLabel(parts.map((p) => p.toolName))}</span>
        {failed ? <TriangleAlert className="size-3 shrink-0 text-destructive" /> : null}
      </CollapsibleTrigger>
      <CollapsibleContent className="ml-3 border-l pl-1">
        {parts.map((p, i) => (
          <ReadRow key={i} {...p} />
        ))}
      </CollapsibleContent>
    </Collapsible>
  );
}

type Cluster = { kind: "reads"; parts: ToolRowProps[] } | { kind: "one"; part: ToolRowProps };

/** Folds runs of two or more consecutive reads into one cluster; every other call stays its own row. */
export function clusterTools(parts: ToolRowProps[]): Cluster[] {
  const out: Cluster[] = [];
  let reads: ToolRowProps[] = [];
  const flush = () => {
    if (reads.length === 1) out.push({ kind: "one", part: reads[0]! });
    else if (reads.length) out.push({ kind: "reads", parts: reads });
    reads = [];
  };
  for (const p of parts) {
    if (toolKind(p.toolName) === "read") reads.push(p);
    else (flush(), out.push({ kind: "one", part: p }));
  }
  flush();
  return out;
}

/** Above this many rows, a finished run of tool calls folds behind a one-line summary. */
const FOLD_AFTER = 5;

/**
 * A run of consecutive tool calls. Reads fold into one muted row, edits show their line counts, commands their exit code.
 * A long run that has finished collapses behind a summary line, unless one of its calls failed.
 */
export function ToolGroup({ startIndex, endIndex }: { startIndex: number; endIndex: number; children?: ReactNode }) {
  const all = useAuiState((s) => s.message.parts);
  const active = useAuiState((s) => s.message.status?.type === "running" && endIndex === s.message.parts.length - 1);
  const parts = useMemo(
    () =>
      all.slice(startIndex, endIndex + 1).flatMap((p): ToolRowProps[] => (p.type === "tool-call" ? [{ toolName: p.toolName, argsText: p.argsText, result: p.result, isError: p.isError, artifact: p.artifact }] : [])),
    [all, startIndex, endIndex],
  );
  const clusters = useMemo(() => clusterTools(parts), [parts]);
  const failed = parts.some((p) => p.isError || (toolKind(p.toolName) === "command" && p.result !== undefined && (commandResult(resultText(p.result)).exitCode ?? 0) !== 0));
  const [picked, setOpen] = useState<boolean>();
  const rows = clusters.map((c, i) => (c.kind === "reads" ? <ReadCluster key={i} parts={c.parts} /> : <ToolRow key={i} {...c.part} />));
  if (clusters.length <= FOLD_AFTER) return <div className="my-1.5 space-y-px">{rows}</div>;
  const open = picked ?? (active || failed);
  const changes = aggregateChanges(parts.map((p) => ({ name: p.toolName, args: p.argsText ?? "", isError: p.isError })));
  const commands = parts.filter((p) => toolKind(p.toolName) === "command").length;
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="my-1.5">
      <CollapsibleTrigger className="group flex w-full min-w-0 items-center gap-2 rounded-md px-2 py-1 text-left text-xs text-muted-foreground hover:bg-muted/60 hover:text-foreground">
        {chevron}
        {active ? <Loader2 className="size-3.5 shrink-0 animate-spin" /> : failed ? <TriangleAlert className="size-3.5 shrink-0 text-destructive" /> : <Check className="size-3.5 shrink-0" />}
        <span className="shrink-0 font-medium text-foreground">{active ? "Working…" : "Worked"}</span>
        <span className="truncate">
          {[plural(parts.length, "step"), changes.files.length ? `edited ${plural(changes.files.length, "file")}` : "", commands ? `ran ${plural(commands, "command")}` : ""].filter(Boolean).join(" · ")}
        </span>
        {changes.files.length ? <DiffStat added={changes.added} removed={changes.removed} className="ml-auto pl-2 text-[11px]" /> : null}
      </CollapsibleTrigger>
      <CollapsibleContent className="mt-0.5 ml-3.5 space-y-px border-l pl-1.5">{rows}</CollapsibleContent>
    </Collapsible>
  );
}

/** The project whose memory review queue a "proposed" note links to (undefined: the user's global memory). */
export const MemoryLinkContext = createContext<string | undefined>(undefined);

export function MemoryNote({ data }: { data: unknown }) {
  const d = data as { action?: string; title?: string; text?: string; proposed?: boolean };
  const project = useContext(MemoryLinkContext);
  const verb = d.action === "proposed" ? "suggested a memory" : d.action === "deleted" ? "deleted a memory" : d.action === "updated" ? "updated a memory" : "saved a memory";
  return (
    <div className="my-1 flex flex-wrap items-center gap-1.5 rounded-md border border-dashed px-3 py-1.5 text-xs text-muted-foreground">
      <Brain className="size-3" />
      <span>
        {verb}: <span className="text-foreground">{d.title}</span>
      </span>
      {d.proposed ? (
        project ? (
          <Link to="/p/$projectId" params={{ projectId: project }} search={{ tab: "memory" }} className="ml-auto text-primary underline">
            Review
          </Link>
        ) : (
          <Link to="/memory" className="ml-auto text-primary underline">
            Review
          </Link>
        )
      ) : null}
    </div>
  );
}
