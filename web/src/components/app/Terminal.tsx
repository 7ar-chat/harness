// An interactive terminal in a sandbox workspace (xterm.js over the server's terminal WebSocket, see
// hosts/httpapi/terminal.go). Used by a workflow step's "Take over"; the session page can mount it as a tab with
// `<Terminal path={threadTerminalPath(threadId)} />`.
//
// The server's CSP forbids inline <style> elements, and xterm's DOM renderer writes its colours and cell sizes into
// some. adoptXtermStyles copies them into a constructed stylesheet (document.adoptedStyleSheets), which the CSP does
// not govern, and keeps it in step as xterm rewrites them, so nothing in the CSP has to be relaxed.
import { FitAddon } from "@xterm/addon-fit";
import { Terminal as XTerm, type ITheme } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { RotateCcw } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { parseControl, terminalUrl } from "@/lib/terminal";
import { cn } from "@/lib/utils";

export { parseControl, stepTerminalPath, terminalUrl, threadTerminalPath, type TerminalControl } from "@/lib/terminal";

const LIGHT: ITheme = { background: "#ffffff", foreground: "#1f2328", cursor: "#1f2328", selectionBackground: "#b6d7ff" };
const DARK: ITheme = { background: "#0d1117", foreground: "#e6edf3", cursor: "#e6edf3", selectionBackground: "#264f78" };
const isDark = () => document.documentElement.classList.contains("dark");

/** Mirrors the <style> elements xterm puts under root into one adopted stylesheet; returns the cleanup. */
export function adoptXtermStyles(root: HTMLElement): () => void {
  const Sheet = globalThis.CSSStyleSheet as (typeof CSSStyleSheet & { prototype: { replaceSync?: unknown } }) | undefined;
  if (!Sheet || typeof Sheet.prototype.replaceSync !== "function" || !("adoptedStyleSheets" in document)) return () => {};
  const sheet = new Sheet();
  const sync = () => {
    const css = Array.from(root.querySelectorAll("style"), (s) => s.textContent ?? "").join("\n");
    try {
      sheet.replaceSync(css);
    } catch {
      /* a rule the engine rejects: keep the last good sheet */
    }
  };
  document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
  sync();
  const mo = new MutationObserver(sync);
  mo.observe(root, { subtree: true, childList: true, characterData: true });
  return () => {
    mo.disconnect();
    document.adoptedStyleSheets = document.adoptedStyleSheets.filter((s) => s !== sheet);
  };
}

type State = { kind: "connecting" } | { kind: "open" } | { kind: "exited"; code: number } | { kind: "error"; message: string };

/** A shell in a sandbox workspace. `path` is the API path of the terminal (threadTerminalPath, stepTerminalPath). */
export function Terminal({ path, cwd, className, onExit }: { path: string; cwd?: string; className?: string; onExit?: (code: number) => void }) {
  const host = useRef<HTMLDivElement>(null);
  const [state, setState] = useState<State>({ kind: "connecting" });
  const [attempt, setAttempt] = useState(0);
  const exitRef = useRef(onExit);
  exitRef.current = onExit;

  useEffect(() => {
    const el = host.current;
    if (!el) return;
    setState({ kind: "connecting" });
    const unadopt = adoptXtermStyles(el);
    const term = new XTerm({ cursorBlink: true, fontFamily: '"JetBrains Mono Variable", ui-monospace, monospace', fontSize: 13, theme: isDark() ? DARK : LIGHT, scrollback: 5000 });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);
    try {
      fit.fit();
    } catch {
      /* not laid out yet */
    }
    const ws = new WebSocket(terminalUrl(path, { cwd, cols: term.cols, rows: term.rows }));
    ws.binaryType = "arraybuffer";
    const send = (m: object) => ws.readyState === WebSocket.OPEN && ws.send(JSON.stringify(m));
    let ended = false;
    ws.onmessage = (e) => {
      if (typeof e.data !== "string") {
        term.write(new Uint8Array(e.data as ArrayBuffer));
        return;
      }
      const m = parseControl(e.data);
      if (!m) return;
      if (m.type === "ready") {
        setState({ kind: "open" });
        send({ type: "resize", cols: term.cols, rows: term.rows });
        term.focus();
      } else if (m.type === "exit") {
        ended = true;
        setState({ kind: "exited", code: m.code });
        exitRef.current?.(m.code);
      } else {
        ended = true;
        setState({ kind: "error", message: m.message });
      }
    };
    ws.onclose = () => {
      if (!ended) setState((s) => (s.kind === "open" ? { kind: "error", message: "The connection to the terminal was lost." } : s.kind === "connecting" ? { kind: "error", message: "The terminal could not be opened (no access, or the server has no sandbox)." } : s));
    };
    const input = term.onData((data) => send({ type: "input", data }));
    const resized = term.onResize(({ cols, rows }) => send({ type: "resize", cols, rows }));
    const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => {
      try {
        fit.fit();
      } catch {
        /* hidden */
      }
    });
    ro?.observe(el);
    const themeMo = new MutationObserver(() => (term.options.theme = isDark() ? DARK : LIGHT));
    themeMo.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });
    return () => {
      ended = true;
      themeMo.disconnect();
      ro?.disconnect();
      input.dispose();
      resized.dispose();
      ws.close();
      term.dispose();
      unadopt();
    };
  }, [path, cwd, attempt]);

  return (
    <div className={cn("flex min-h-0 flex-col gap-1", className)}>
      <div ref={host} role="application" aria-label="Terminal" className="min-h-48 flex-1 overflow-hidden rounded-md border bg-white p-1 dark:bg-[#0d1117]" />
      {state.kind !== "open" ? (
        <div className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
          <span>{state.kind === "connecting" ? "Connecting to the workspace…" : state.kind === "exited" ? `The shell exited (code ${state.code}).` : state.message}</span>
          {state.kind !== "connecting" ? (
            <Button size="sm" variant="ghost" onClick={() => setAttempt((a) => a + 1)}>
              <RotateCcw /> Reconnect
            </Button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

export default Terminal;
