import { describe, expect, it } from "vitest";
import { confirmSentence, isWorkTool, parseWorkDetail, parseWorkLine, workCards, workHeadline } from "./work";

// Answers as app/product/mcpserver/tools.go writes them.
const LIST = `3 item(s), 2 waiting for a person:
- session s1 [needs_you: approval] Fix the login page · web · on it: bob (via mcp) · started 2h ago · wants to run bash npm test · https://7ar.test/#/t/s1
- task t2 [needs_you: merge] Merge the cache PR · api · on it: alice · started 3d ago · PR #12 open · (web only) · /p/p1?tab=tasks&task=t2
- task t1 [running] Add rate limits · api · on it: alice (via web) · started just now · writing the middleware · /p/p1?tab=tasks&task=t1`;

const DETAIL = `task t2: Merge the cache PR
Project: api
State: needs_you (blocked)
On it: alice (via web)
When: started 3d ago, last activity 1h ago
Pull request: #12 (open) https://github.com/x/api/pull/12
Link: https://7ar.test/#/tasks/t2

Waiting for: merge
  Reason: ready to merge: awaiting a human
  Must be answered in the web app (merges are web-only): https://7ar.test/#/tasks/t2

Actions available from here: cancel`;

describe("work lines", () => {
  it("reads every field of a list line", () => {
    expect(parseWorkLine(LIST.split("\n")[1]!)).toEqual({
      kind: "session", id: "s1", state: "needs_you", need: "approval", title: "Fix the login page", project: "web", owner: "bob", via: "mcp",
      when: "started 2h ago", detail: "wants to run bash npm test", url: "https://7ar.test/#/t/s1",
    });
    expect(parseWorkLine(LIST.split("\n")[2]!)).toMatchObject({ kind: "task", id: "t2", need: "merge", pr: "PR #12 open", webOnly: true, url: "/p/p1?tab=tasks&task=t2" });
    expect(parseWorkLine(LIST.split("\n")[2]!)?.detail).toBeUndefined();
    expect(parseWorkLine(LIST.split("\n")[3]!)).toMatchObject({ state: "running", when: "started just now", detail: "writing the middleware" });
  });

  it("ignores lines that are not items, and lists in a sub-items block", () => {
    expect(parseWorkLine("3 item(s), 2 waiting for a person:")).toBeUndefined();
    expect(parseWorkLine("- api (id p1) · role: owner")).toBeUndefined();
    expect(workCards("list_work", LIST).map((c) => c.id)).toEqual(["s1", "t2", "t1"]);
    expect(workCards("whats_waiting", "2 item(s) waiting, in 1 project(s).\n\napi (2):\n- task t2 [needs_you: merge] Merge · on it: alice · /x").map((c) => c.id)).toEqual(["t2"]);
    expect(workHeadline("list_work", LIST)).toBe("3 item(s), 2 waiting for a person:");
  });

  it("reads get_work's detail and create_work's answer", () => {
    expect(parseWorkDetail(DETAIL)).toMatchObject({
      kind: "task", id: "t2", title: "Merge the cache PR", state: "needs_you", project: "api", owner: "alice", via: "web", when: "started 3d ago",
      pr: "PR #12 open", url: "https://7ar.test/#/tasks/t2", need: "merge", detail: "ready to merge: awaiting a human", webOnly: true,
    });
    const created = workCards("create_work", "Created session new1: Explore caching\nState: queued\nLink: /t/new1");
    expect(created).toEqual([{ kind: "session", id: "new1", title: "Explore caching", state: "queued", url: "/t/new1" }]);
    expect(workHeadline("create_work", "Created session new1: Explore caching\nState: queued\nLink: /t/new1")).toBe("Created");
  });

  it("shows the related work of a blocked create and of a check, and the new state after an action", () => {
    expect(workCards("create_work", "NOT CREATED: related work found (verdict: duplicate).\nRelated work:\n- [in_progress 90%] Bob's task")).toEqual([]);
    expect(workHeadline("check_work", "Verdict: duplicate\nRelated work:")).toBe("Verdict: duplicate");
    const acted = workCards("act_on_work", "Done: retry on task t1.\nNow: task t1 [running] Add rate limits · api · on it: alice · started 1h ago · /p/p1?tab=tasks&task=t1");
    expect(acted).toMatchObject([{ id: "t1", state: "running", owner: "alice", project: "api" }]);
    expect(workCards("act_on_work", "NOT DONE: approve on session s1 must be taken in the web app (x). Send the person this link to do it there: /t/s1")).toEqual([]);
  });

  it("knows the work tools", () => {
    expect(isWorkTool("list_work") && isWorkTool("act_on_work") && !isWorkTool("list_files")).toBe(true);
  });

  it("says what a confirmation does", () => {
    expect(confirmSentence("act_on_work", '{"action":"retry","id":"t1","kind":"task","text":"use the fake"}')).toBe("Retry task t1: “use the fake”");
    expect(confirmSentence("act_on_work", '{"action":"raise_budget","budget_usd":12,"id":"t1","kind":"task"}')).toBe("Raise the budget of task t1 to $12");
    expect(confirmSentence("create_work", '{"acknowledged":"tok","title":"Dark mode"}')).toBe("Start “Dark mode”, despite the related work found");
    expect(confirmSentence("execute_command", '{"command":"ls"}')).toBeUndefined();
    expect(confirmSentence("act_on_work", "not json")).toBeUndefined();
  });
});
