// The terminal socket's addresses and messages (hosts/httpapi/terminal.go), apart from xterm so pages can link a
// terminal without loading it.

/** The terminal of a conversation's sandbox. */
export const threadTerminalPath = (threadId: string) => `/threads/${encodeURIComponent(threadId)}/terminal`;
/** The terminal of a workflow step's workspace. */
export const stepTerminalPath = (runId: string, nodeId: string) => `/workflow-runs/${encodeURIComponent(runId)}/nodes/${encodeURIComponent(nodeId)}/terminal`;

/** The WebSocket address of an API terminal path, on this page's origin (ws: or wss: like the page). */
export function terminalUrl(path: string, opts: { cwd?: string; cols?: number; rows?: number } = {}, loc: Pick<Location, "protocol" | "host"> = window.location) {
  const q = new URLSearchParams();
  if (opts.cwd) q.set("cwd", opts.cwd);
  if (opts.cols) q.set("cols", String(opts.cols));
  if (opts.rows) q.set("rows", String(opts.rows));
  const qs = q.toString();
  return `${loc.protocol === "https:" ? "wss:" : "ws:"}//${loc.host}/api${path}${qs ? `?${qs}` : ""}`;
}

/** A control message of the terminal socket (the screen itself comes as binary frames). */
export type TerminalControl = { type: "ready" } | { type: "exit"; code: number } | { type: "error"; code: string; message: string };

export function parseControl(data: string): TerminalControl | null {
  try {
    const m = JSON.parse(data) as { type?: string } | null;
    return m && (m.type === "ready" || m.type === "exit" || m.type === "error") ? (m as TerminalControl) : null;
  } catch {
    return null;
  }
}
