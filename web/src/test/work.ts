// Fixtures of the work layer: a check's result and the 409 related_work answer that carries it.
import type { WorkCheckResult } from "@/api/work";
import { reply } from "./fetch";

const T = "2026-12-01T10:00:00Z";

export const related: WorkCheckResult = {
  verdict: "duplicate",
  token: "tok-1",
  related: [
    {
      relation: "in_progress", score: 0.9, why: "Bob's task, running for 2h",
      item: { kind: "task", id: "t1", projectId: "p1", title: "Add dark mode", owner: "bob", state: "running", rawState: "running", url: "https://h.example/#/p/p1?tab=tasks&task=t1", createdAt: T, updatedAt: T },
    },
    {
      relation: "done", score: 0.7, why: "merged in #112 last week (Alice's task)",
      item: { kind: "task", id: "t0", projectId: "p1", title: "Dark theme", owner: "alice", state: "done", rawState: "done", url: "/p/p1?tab=tasks&task=t0", pr: { number: 112, url: "https://github.com/acme/api/pull/112", state: "merged" }, createdAt: T, updatedAt: T },
    },
    { relation: "decided_against", score: 0.6, why: "decided on 3 March: no theming before 2.0", memory: { id: "m1", text: "No theming before 2.0." } },
    {
      relation: "similar", score: 0.4, why: "Carol's session, idle since yesterday",
      item: { kind: "session", id: "s1", projectId: "p1", title: "Colors", owner: "carol", state: "idle", rawState: "idle", url: "/t/s1", createdAt: T, updatedAt: T },
    },
  ],
};

export const conflict = (r: WorkCheckResult = related) => reply(409, { error: { code: "related_work", message: "Someone is already on this." }, related: r });

