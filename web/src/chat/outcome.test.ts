import { describe, expect, it } from "vitest";
import type { ChatMessage } from "./model";
import { aggregateChanges, commandResult, fileEditOf, formatElapsed, lineStat, plural, sessionOutcome, tail, toolKind } from "./outcome";
import { clusterTools, readsLabel } from "./parts";

const edit = (path: string, oldText: string, newText: string) => ({ name: "edit_file", args: JSON.stringify({ path, oldText, newText }) });
const write = (path: string, content: string) => ({ name: "write_file", args: JSON.stringify({ path, content }) });

describe("plural", () => {
  it("uses the singular only for exactly one", () => {
    expect(plural(1, "step")).toBe("1 step");
    expect(plural(0, "step")).toBe("0 steps");
    expect(plural(2, "step")).toBe("2 steps");
    expect(plural(3, "entry", "entries")).toBe("3 entries");
  });
});

describe("toolKind", () => {
  it("sorts the built-in tools into commands, edits and reads", () => {
    expect(["execute_command", "bash", "edit_file", "write_file", "read_file", "search_files", "list_files", "update_plan"].map(toolKind)).toEqual(["command", "command", "edit", "edit", "read", "read", "read", "other"]);
  });
});

describe("lineStat", () => {
  it("counts a replaced line as one removed and one added", () => {
    expect(lineStat("a\nb\nc\n", "a\nB\nc\n")).toEqual({ added: 1, removed: 1 });
  });
  it("counts pure insertions and deletions", () => {
    expect(lineStat("a\nc", "a\nb1\nb2\nc")).toEqual({ added: 2, removed: 0 });
    expect(lineStat("a\nb\nc", "a")).toEqual({ added: 0, removed: 2 });
  });
  it("matches the screenshot's edit: one sleep replaced by a five-line select", () => {
    const old = "\ttime.Sleep(10 * time.Millisecond)";
    const neu = "\tselect {\n\tcase <-done:\n\tcase <-time.After(time.Second):\n\t\tt.Fatal(\"timeout\")\n\t}";
    expect(lineStat(old, neu)).toEqual({ added: 5, removed: 1 });
  });
  it("keeps lines common to both sides out of the count, wherever they are", () => {
    expect(lineStat("x\nkeep\ny", "keep\nz")).toEqual({ added: 1, removed: 2 });
  });
});

describe("fileEditOf", () => {
  it("counts every line of a write as added", () => {
    expect(fileEditOf("write_file", { path: "a.txt", content: "one\ntwo\n" })).toMatchObject({ path: "a.txt", added: 2, removed: 0, write: true });
  });
  it("reads an edit from its JSON arguments and ignores other tools", () => {
    expect(fileEditOf("edit_file", JSON.stringify({ path: "b.go", oldText: "x", newText: "y" }))).toMatchObject({ path: "b.go", added: 1, removed: 1, write: false });
    expect(fileEditOf("read_file", { path: "b.go" })).toBeNull();
  });
});

describe("aggregateChanges", () => {
  it("sums the edits per file in first-touched order, with session totals", () => {
    const c = aggregateChanges([edit("b.go", "1", "2"), write("a.md", "x\ny\nz"), edit("b.go", "p\nq", "p"), { name: "read_file", args: "{}" }]);
    expect(c.files).toEqual([
      { path: "b.go", added: 1, removed: 2, edits: 2 },
      { path: "a.md", added: 3, removed: 0, edits: 1 },
    ]);
    expect([c.added, c.removed]).toEqual([4, 2]);
  });
  it("leaves out edits that failed", () => {
    expect(aggregateChanges([{ ...edit("a.go", "x", "y"), isError: true }]).files).toEqual([]);
  });
});

describe("commandResult", () => {
  it("reads the command tool's JSON", () => {
    expect(commandResult(JSON.stringify({ exitCode: 1, stdout: "ok\n", stderr: "FAIL" }))).toEqual({ exitCode: 1, stdout: "ok\n", stderr: "FAIL", text: "ok\nFAIL" });
  });
  it("finds the exit code in a cut result and keeps plain text as it is", () => {
    expect(commandResult('{"stdout":"…cut", "exitCode": 2').exitCode).toBe(2);
    expect(commandResult("plain output")).toMatchObject({ exitCode: undefined, text: "plain output" });
    expect(commandResult(undefined).text).toBe("");
  });
  it("tail keeps the last lines", () => {
    expect(tail("1\n2\n3\n4\n", 2)).toBe("3\n4");
  });
});

describe("sessionOutcome", () => {
  const tool = (id: string, name: string, args: unknown, result?: string, isError?: boolean) => ({ kind: "tool" as const, id, name, args: JSON.stringify(args), result, isError, output: "", ended: true });
  it("gives the changes, the last command with its exit code, and the last run's times", () => {
    const msgs: ChatMessage[] = [
      { id: "u1", role: "user", parts: [{ kind: "text", id: "u1", text: "fix it" }], createdAt: "2026-01-01T10:00:00Z" },
      {
        id: "a1",
        role: "assistant",
        createdAt: "2026-01-01T10:03:12Z",
        parts: [
          tool("c1", "execute_command", { command: "go test ./..." }, JSON.stringify({ exitCode: 1 })),
          tool("c2", "edit_file", { path: "x.go", oldText: "a", newText: "b\nc" }, "{}"),
          tool("c3", "execute_command", { command: "go test ./... -count=20" }, JSON.stringify({ exitCode: 0, stdout: "ok" })),
        ],
      },
      { id: "s1", role: "user", steer: true, parts: [{ kind: "text", id: "s1", text: "also this" }], createdAt: "2026-01-01T10:01:00Z" },
    ];
    const o = sessionOutcome(msgs);
    expect(o.changes.files).toEqual([{ path: "x.go", added: 2, removed: 1, edits: 1 }]);
    expect(o.lastCommand).toEqual({ command: "go test ./... -count=20", exitCode: 0, failed: false, running: false });
    expect([o.startedAt, o.endedAt]).toEqual(["2026-01-01T10:00:00Z", "2026-01-01T10:03:12Z"]);
  });
  it("marks a failing last command and one still running", () => {
    const failing = sessionOutcome([{ id: "a", role: "assistant", parts: [tool("c", "bash", { command: "make" }, JSON.stringify({ exitCode: 2 }))] }]);
    expect(failing.lastCommand).toMatchObject({ exitCode: 2, failed: true });
    const running = sessionOutcome([{ id: "a", role: "assistant", parts: [tool("c", "bash", { command: "make" })] }]);
    expect(running.lastCommand).toMatchObject({ running: true, failed: false });
  });
});

describe("formatElapsed", () => {
  it("is short and stable in width", () => {
    expect([formatElapsed(4_200), formatElapsed(192_000), formatElapsed(3_840_000)]).toEqual(["4s", "3m 12s", "1h 04m"]);
  });
});

describe("tool clusters", () => {
  const p = (toolName: string) => ({ toolName, argsText: "{}" });
  it("folds two or more consecutive reads into one cluster and keeps a lone read as a row", () => {
    const c = clusterTools([p("read_file"), p("read_file"), p("search_files"), p("edit_file"), p("read_file"), p("execute_command")]);
    expect(c.map((x) => (x.kind === "reads" ? `reads:${x.parts.length}` : x.part.toolName))).toEqual(["reads:3", "edit_file", "read_file", "execute_command"]);
  });
  it("names a cluster by what it did", () => {
    expect(readsLabel(["read_file", "read_file", "read_file", "read_file", "read_file"])).toBe("Read 5 files");
    expect(readsLabel(["read_file", "search_files"])).toBe("Read 1 file, 1 search");
    expect(readsLabel(["search_files", "grep"])).toBe("Searched 2 times");
  });
});
