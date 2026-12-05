// What a session amounts to, derived from its transcript: the files it changed (with +/- line counts from the edit and
// write tool calls already in the stream), the last command it ran and its exit code, and how long the last run took.
// Pure functions, shared by the session's outcome strip, the tool rows and the Changes list.
import { editOf, parseArgs } from "@/lib/agui";
import type { ChatMessage } from "./model";

export { plural } from "@/lib/plural";

export type ToolKind = "command" | "edit" | "read" | "other";

const COMMANDS = new Set(["execute_command", "run_command", "bash", "shell"]);
const EDITS = new Set(["edit_file", "write_file"]);
const READS = new Set(["read_file", "view_file", "list_files", "search_files", "grep", "glob", "ls", "search", "find_files"]);

export function toolKind(name: string): ToolKind {
  if (COMMANDS.has(name)) return "command";
  if (EDITS.has(name)) return "edit";
  if (READS.has(name)) return "read";
  return "other";
}

export interface LineStat {
  added: number;
  removed: number;
}

const lines = (s: string): string[] => {
  if (!s) return [];
  const l = s.split("\n");
  if (l[l.length - 1] === "") l.pop(); // a trailing newline ends the last line, it does not start one
  return l;
};

/** Lines added and removed going from oldText to newText (a line diff: common prefix and suffix, then an LCS of the rest). */
export function lineStat(oldText: string, newText: string): LineStat {
  const a = lines(oldText);
  const b = lines(newText);
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let ea = a.length;
  let eb = b.length;
  while (ea > start && eb > start && a[ea - 1] === b[eb - 1]) (ea--, eb--);
  const x = a.slice(start, ea);
  const y = b.slice(start, eb);
  if (!x.length || !y.length) return { added: y.length, removed: x.length };
  // The middle is small for an edit_file call; a huge one is counted as fully replaced rather than diffed.
  if (x.length * y.length > 4_000_000) return { added: y.length, removed: x.length };
  let prev = new Array<number>(y.length + 1).fill(0);
  for (let i = 1; i <= x.length; i++) {
    const cur = new Array<number>(y.length + 1).fill(0);
    for (let j = 1; j <= y.length; j++) cur[j] = x[i - 1] === y[j - 1] ? prev[j - 1]! + 1 : Math.max(prev[j]!, cur[j - 1]!);
    prev = cur;
  }
  const common = prev[y.length]!;
  return { added: y.length - common, removed: x.length - common };
}

export interface FileEdit extends LineStat {
  path: string;
  oldText: string;
  newText: string;
  /** A write_file call: the file's previous content is unknown, every line counts as added. */
  write: boolean;
}

/** The file change a tool call makes, with its line counts; null for any other call. */
export function fileEditOf(name: string, args: Record<string, unknown> | string): FileEdit | null {
  const a = typeof args === "string" ? parseArgs(args) : args;
  if (name === "write_file") {
    if (typeof a.content !== "string") return null;
    const path = typeof a.path === "string" ? a.path : "";
    return { path, oldText: "", newText: a.content, write: true, ...lineStat("", a.content) };
  }
  const e = editOf(name, a);
  return e ? { ...e, write: false, ...lineStat(e.oldText, e.newText) } : null;
}

export interface FileChange extends LineStat {
  path: string;
  /** How many tool calls touched the file. */
  edits: number;
}

export interface Changes extends LineStat {
  files: FileChange[];
}

interface ToolLike {
  name: string;
  args: string;
  isError?: boolean;
  result?: string;
}

/** Sums the successful edit/write calls per file, in the order the files were first touched. */
export function aggregateChanges(tools: ToolLike[]): Changes {
  const by = new Map<string, FileChange>();
  for (const t of tools) {
    if (t.isError) continue;
    const e = fileEditOf(t.name, t.args);
    if (!e) continue;
    const f = by.get(e.path) ?? { path: e.path, added: 0, removed: 0, edits: 0 };
    f.added += e.added;
    f.removed += e.removed;
    f.edits++;
    by.set(e.path, f);
  }
  const files = [...by.values()];
  return { files, added: files.reduce((n, f) => n + f.added, 0), removed: files.reduce((n, f) => n + f.removed, 0) };
}

export interface CommandResult {
  exitCode?: number;
  stdout: string;
  stderr: string;
  /** The output as one text (stdout then stderr), or the raw result when it is not the JSON the command tool answers. */
  text: string;
}

const exitRe = /"exitCode"\s*:\s*(-?\d+)/g;

/** Reads a command tool's result: JSON {exitCode, stdout, stderr}, or a cut/spilled text that still names its exit code. */
export function commandResult(result?: string): CommandResult {
  if (!result) return { stdout: "", stderr: "", text: "" };
  try {
    const v = JSON.parse(result) as Record<string, unknown>;
    if (v && typeof v === "object" && !Array.isArray(v)) {
      const stdout = typeof v.stdout === "string" ? v.stdout : typeof v.stdoutTail === "string" ? v.stdoutTail : typeof v.output === "string" ? v.output : "";
      const stderr = typeof v.stderr === "string" ? v.stderr : typeof v.stderrTail === "string" ? v.stderrTail : "";
      const exitCode = typeof v.exitCode === "number" ? v.exitCode : undefined;
      const text = stdout + (stdout && stderr && !stdout.endsWith("\n") ? "\n" : "") + stderr;
      return { exitCode, stdout, stderr, text: text || (exitCode === undefined ? result : "") };
    }
  } catch {
    /* not JSON */
  }
  const m = [...result.matchAll(exitRe)];
  const last = m[m.length - 1];
  return { exitCode: last ? Number(last[1]) : undefined, stdout: result, stderr: "", text: result };
}

/** The last n lines of a text. */
export function tail(text: string, n = 15): string {
  const l = text.replace(/\s+$/, "").split("\n");
  return l.length > n ? l.slice(-n).join("\n") : l.join("\n");
}

export interface LastCommand {
  command: string;
  exitCode?: number;
  failed: boolean;
  running: boolean;
}

export interface SessionOutcome {
  changes: Changes;
  lastCommand?: LastCommand;
  /** When the last prompt was sent (the start of the last run), and when its last reply part was saved. */
  startedAt?: string;
  endedAt?: string;
}

/** Everything the outcome strip shows that the transcript knows. */
export function sessionOutcome(messages: ChatMessage[]): SessionOutcome {
  const tools: (ToolLike & { ended: boolean })[] = [];
  let startedAt: string | undefined;
  let endedAt: string | undefined;
  for (const m of messages) {
    // A prompt starts a run (a message just sent has no time yet: the strip then counts from when it saw the run start).
    if (m.role === "user" && !m.steer) (startedAt = m.createdAt), (endedAt = undefined);
    if (m.role === "assistant" && (m.endedAt ?? m.createdAt)) endedAt = m.endedAt ?? m.createdAt;
    for (const p of m.parts) if (p.kind === "tool") tools.push({ name: p.name, args: p.args, isError: p.isError, result: p.result, ended: p.ended || p.result !== undefined });
  }
  let lastCommand: LastCommand | undefined;
  for (let i = tools.length - 1; i >= 0; i--) {
    const t = tools[i]!;
    if (toolKind(t.name) !== "command") continue;
    const a = parseArgs(t.args);
    const command = typeof a.command === "string" ? a.command : typeof a.cmd === "string" ? a.cmd : "";
    const r = commandResult(t.result);
    const running = t.result === undefined && !t.isError;
    lastCommand = { command, exitCode: r.exitCode, failed: !!t.isError || (r.exitCode !== undefined && r.exitCode !== 0), running };
    break;
  }
  return { changes: aggregateChanges(tools), lastCommand, startedAt, endedAt };
}

/** "45s", "3m 12s", "1h 04m". */
export function formatElapsed(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, "0")}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}
