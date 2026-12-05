import { describe, expect, it } from "vitest";
import { parseControl, stepTerminalPath, terminalUrl, threadTerminalPath } from "./terminal";

describe("terminal socket", () => {
  it("addresses the API on the page's origin, wss: under https", () => {
    expect(terminalUrl(threadTerminalPath("t 1"), { cols: 80, rows: 24 }, { protocol: "https:", host: "h.example" })).toBe("wss://h.example/api/threads/t%201/terminal?cols=80&rows=24");
    expect(terminalUrl(stepTerminalPath("r1", "plan"), { cwd: "/workspace/src" }, { protocol: "http:", host: "localhost:5173" })).toBe("ws://localhost:5173/api/workflow-runs/r1/nodes/plan/terminal?cwd=%2Fworkspace%2Fsrc");
  });

  it("reads the control messages and ignores anything else", () => {
    expect(parseControl('{"type":"exit","code":2}')).toEqual({ type: "exit", code: 2 });
    expect(parseControl('{"type":"error","code":"not_supported","message":"no"}')?.type).toBe("error");
    expect(parseControl('{"type":"other"}')).toBeNull();
    expect(parseControl("not json")).toBeNull();
    expect(parseControl("null")).toBeNull();
  });
});
