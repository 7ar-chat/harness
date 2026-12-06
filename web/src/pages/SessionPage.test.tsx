import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Message, Thread } from "@/api/types";
import { mockFetch, reply, type Call } from "@/test/fetch";
import { me, overview, project, shellRoutes, thread as summary } from "@/test/fixtures";
import { memoryList, memoryStats } from "@/test/memory";
import { renderApp } from "@/test/render";
import { related } from "@/test/work";

const T = "2026-01-01T00:00:00Z";
const msg = (id: string, role: Message["role"], content: string, extra: Partial<Message> = {}): Message => ({ id, role, content, createdAt: T, ...extra });
const full = (extra: Partial<Thread> = {}): Thread => ({ id: "t1", title: "Flaky test", pinned: false, status: "idle", createdBy: "alice", createdAt: T, updatedAt: T, activeRun: null, pendingApproval: null, pendingQuestion: null, messages: [], ...extra });
const routes = (t: unknown, extra: Record<string, unknown> = {}) => ({
  ...shellRoutes(overview({ personal: [summary("t1", { title: "Flaky test" })] })),
  "GET /api/threads/t1": t,
  "GET /api/models": { models: ["gpt-test"], default: "gpt-test" },
  "GET /api/commands": [],
  "GET /api/threads/t1/files": [],
  "GET /api/memory/stats": memoryStats(),
  "GET /api/memory": memoryList(),
  ...extra,
});
const page = () => within(screen.getByRole("main"));

describe("SessionPage", () => {
  it("shows the conversation of the thread with its title and status", async () => {
    // Arrange
    mockFetch(routes(full({ messages: [msg("u1", "user", "Why is the test flaky?", { author: { login: "alice" } }), msg("a1", "assistant", "It depends on the clock.")] })));
    // Act
    await renderApp("/t/t1");
    // Assert
    expect(await page().findByRole("heading", { name: "Flaky test" })).toBeTruthy();
    expect(await page().findByText("Why is the test flaky?")).toBeTruthy();
    expect(await page().findByText("It depends on the clock.")).toBeTruthy();
    expect(page().queryByText(/Send a message to start/)).toBeNull();
  });

  it("shows the role the last reply took on, and no role chip otherwise (never the access role)", async () => {
    // Arrange
    mockFetch(routes(full({ role: "owner", agentRole: "reviewer", messages: [msg("a1", "assistant", "Reviewed.")] })));
    // Act
    await renderApp("/t/t1");
    // Assert
    expect((await page().findByTestId("agent-role")).textContent).toContain("reviewer");
    expect(page().queryByText("role owner")).toBeNull();
  });

  it("has no role chip for a thread that ran without a role", async () => {
    mockFetch(routes(full({ role: "owner", messages: [msg("a1", "assistant", "Done.")] })));
    await renderApp("/t/t1");
    await page().findByText("Done.");
    expect(page().queryByTestId("agent-role")).toBeNull();
    expect(page().queryByText(/^role /)).toBeNull();
  });

  it("a personal session puts the explorer in the Personal context, not in the first project", async () => {
    // Arrange: a project exists, the open session belongs to nobody's project
    const p = project("p1", { name: "payments", role: "owner" });
    mockFetch({
      ...routes(full({ messages: [msg("a1", "assistant", "Mine.")] })),
      ...shellRoutes(overview({ projects: [{ ...p, threads: [] }], personal: [summary("t1", { title: "Flaky test" })] }), me({ projects: [p] })),
    });
    // Act
    await renderApp("/t/t1");
    await page().findByText("Mine.");
    // Assert
    const explorer = within(screen.getByRole("navigation", { name: "Explorer" }));
    expect(explorer.queryByRole("region", { name: "Work" })).toBeNull();
    expect(explorer.getByRole("region", { name: "Personal sessions" })).toBeTruthy();
    expect(screen.getAllByText("Personal").length).toBeGreaterThan(0);
  });

  it("invites you to start when the thread has no messages", async () => {
    // Arrange
    mockFetch(routes(full()));
    // Act
    await renderApp("/t/t1");
    // Assert
    expect(await page().findByText(/Send a message to start/)).toBeTruthy();
  });

  it("shows the server error with a retry that refetches", async () => {
    // Arrange
    let fail = true;
    mockFetch(routes(null, { "GET /api/threads/t1": () => (fail ? reply(500, { error: { code: "internal", message: "database is down" } }) : full({ title: "Back again" })) }));
    await renderApp("/t/t1");
    expect(await screen.findByText("database is down", {}, { timeout: 4000 })).toBeTruthy();
    // Act
    fail = false;
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    // Assert
    expect(await page().findByRole("heading", { name: "Back again" })).toBeTruthy();
  });

  it("says the session is not found for a missing thread", async () => {
    // Arrange
    mockFetch(routes(null, { "GET /api/threads/t1": reply(404, { error: { code: "not_found", message: "no such thread" } }) }));
    // Act
    await renderApp("/t/t1");
    // Assert
    expect(await screen.findByText("Not found")).toBeTruthy();
  });

  it("sending a message POSTs a run with the page's settings and reloads the thread", async () => {
    // Arrange
    let threads = 0;
    const f = mockFetch(
      routes(null, {
        "GET /api/threads/t1": () => (++threads === 1 ? full() : full({ messages: [msg("u1", "user", "run the tests", { runId: "r1" }), msg("a1", "assistant", "All green.", { runId: "r1" })] })),
        "POST /api/threads/t1/runs": { id: "r1", threadId: "t1", status: "running" },
        "GET /api/runs/r1/events": (_c: Call) => reply(200, 'id: 1\ndata: {"type":"RUN_FINISHED","runId":"r1"}\n\n', { headers: { "Content-Type": "text/event-stream" } }),
      }),
    );
    await renderApp("/t/t1");
    const box = await page().findByRole("textbox", { name: "Message" });
    // Act
    fireEvent.change(box, { target: { value: "run the tests" } });
    fireEvent.click(page().getByRole("button", { name: /Send/ }));
    // Assert
    await waitFor(() => expect(f.find("POST", "/api/threads/t1/runs")).toHaveLength(1));
    expect(f.find("POST", "/api/threads/t1/runs")[0]?.body).toEqual({ message: "run the tests", model: "gpt-test", interactive: true, mode: "build" });
    expect(await page().findByText("All green.")).toBeTruthy();
  });

  it("checks the first message of a project session: related work is shown, Create anyway sends it", async () => {
    const p = project("p1", { name: "payments", role: "owner" });
    const f = mockFetch({
      ...routes(full({ projectId: "p1" })),
      ...shellRoutes(overview({ projects: [{ ...p, threads: [summary("t1", { projectId: "p1" })] }] }), me({ projects: [p] })),
      "GET /api/projects/p1/members": [],
      "GET /api/projects/p1/board": { columns: [] },
      "POST /api/work/check": related,
      "POST /api/threads/t1/runs": { id: "r1", threadId: "t1", status: "running" },
      "GET /api/runs/r1/events": (_c: Call) => reply(200, 'id: 1\ndata: {"type":"RUN_FINISHED","runId":"r1"}\n\n', { headers: { "Content-Type": "text/event-stream" } }),
    });
    await renderApp("/t/t1");
    const box = await page().findByRole("textbox", { name: "Message" });
    fireEvent.change(box, { target: { value: "Add dark mode" } });
    fireEvent.click(page().getByRole("button", { name: /Send/ }));
    const rel = within(await screen.findByRole("dialog", { name: "Related work found" }));
    expect(f.find("POST", "/api/work/check")[0]?.body).toEqual({ projectId: "p1", kind: "session", title: "", body: "Add dark mode" });
    expect(f.find("POST", "/api/threads/t1/runs")).toHaveLength(0);
    fireEvent.click(rel.getByRole("button", { name: "Create anyway" }));
    await waitFor(() => expect(f.find("POST", "/api/threads/t1/runs")).toHaveLength(1));
    expect((f.find("POST", "/api/threads/t1/runs")[0]?.body as { message: string }).message).toBe("Add dark mode");
  });

  it("sums up the outcome: status, files changed with +/-, the last command's exit code, the PR, and the run's duration", async () => {
    // Arrange: a project session that edited one file, wrote another, and ran the tests twice (the last run failed)
    const p = project("p1", { name: "payments", role: "owner" });
    const call = (id: string, name: string, args: unknown) => ({ id, type: "function", function: { name, arguments: JSON.stringify(args) } });
    const t = full({
      projectId: "p1",
      status: "failed",
      branch: "fix/flaky",
      messages: [
        msg("u1", "user", "Fix the flaky test", { author: { login: "alice" }, createdAt: "2026-01-01T10:00:00Z" }),
        msg("a1", "assistant", "", { createdAt: "2026-01-01T10:01:00Z", toolCalls: [call("c1", "read_file", { path: "/workspace/a.go" }), call("c2", "read_file", { path: "/workspace/b.go" }), call("c3", "edit_file", { path: "/workspace/refund_test.go", oldText: "time.Sleep(10)", newText: "select {\n}" }), call("c4", "write_file", { path: "/workspace/notes.md", content: "a\nb\nc" }), call("c5", "execute_command", { command: "go test ./..." })] }),
        msg("r5", "tool", JSON.stringify({ exitCode: 1, stdout: "ok  pkg/a\n--- FAIL: TestRefund\nFAIL" }), { toolCallId: "c5", createdAt: "2026-01-01T10:03:12Z" }),
        msg("a2", "assistant", "The refund test still fails.", { createdAt: "2026-01-01T10:03:12Z" }),
      ],
    });
    mockFetch({
      ...routes(t),
      ...shellRoutes(overview({ projects: [{ ...p, threads: [summary("t1", { projectId: "p1" })] }] }), me({ projects: [p] })),
      "GET /api/projects/p1/members": [],
      "GET /api/projects/p1/board": { columns: [{ id: "review", title: "Review", cards: [{ threadId: "t1", title: "Flaky test", status: "failed", updatedAt: T, taskState: "review", prNumber: 42, prUrl: "https://github.com/o/r/pull/42" }] }] },
    });
    // Act
    await renderApp("/t/t1");
    // Assert: one strip with every fact
    const strip = within(await page().findByRole("group", { name: "Session outcome" }));
    expect(strip.getByText("Failed")).toBeTruthy();
    const files = strip.getByRole("button", { name: /2 files changed/ });
    expect(files).toBeTruthy();
    // the numbers sit beside the button (its name is what it does), in the same segment
    const seg = files.parentElement!;
    expect(seg.textContent).toContain("+5");
    expect(seg.textContent).toContain("−1");
    expect((await strip.findByRole("link", { name: "PR #42" })).getAttribute("href")).toBe("https://github.com/o/r/pull/42");
    expect(strip.getByText("exit 1")).toBeTruthy();
    expect(strip.getByText("3m 12s")).toBeTruthy();
    // The transcript: reads folded and muted, the edit's line counts inline, the failed command open on its output's tail
    expect(page().getByText("Read 2 files")).toBeTruthy();
    const edit = page().getByText("Edited").closest("[data-kind=edit]") as HTMLElement;
    expect(edit.textContent).toContain("+2");
    const failed = screen.getByRole("main").querySelector("[data-kind=command]") as HTMLElement;
    expect(failed.textContent).toContain("go test ./...");
    expect(failed.getAttribute("data-failed")).toBe("true");
    expect(within(failed).getByText(/--- FAIL: TestRefund/)).toBeTruthy();
    // Act: the files segment opens the Changes list, a changed file opens its diff
    fireEvent.click(files);
    const changes = within(await page().findByRole("region", { name: "Changes" }));
    fireEvent.click(changes.getByRole("button", { name: "Open the diff of /workspace/notes.md" }));
    // Assert
    expect(await page().findByRole("region", { name: "Edit of /workspace/notes.md" })).toBeTruthy();
    expect(page().queryByRole("region", { name: "Edit of /workspace/refund_test.go" })).toBeNull();
  });

  it("names each author once: you, other people, and someone's assistant", async () => {
    // Arrange
    mockFetch(
      routes(
        full({
          messages: [
            msg("u1", "user", "Mine", { author: { login: "alice" } }),
            msg("u2", "user", "Also check the settlement test please", { author: { login: "bob", name: "Bob Roe" }, metadata: { steer: true } }),
            msg("u3", "user", "Run the full suite once more", { author: { login: "", kind: "supervisor", onBehalfOf: "carol" } }),
            msg("a1", "assistant", "Done."),
          ],
        }),
      ),
    );
    // Act
    await renderApp("/t/t1");
    await page().findByText("Done.");
    // Assert
    expect(page().getByText("You")).toBeTruthy();
    expect(page().getByText("Bob Roe")).toBeTruthy();
    expect(page().getByText("carol's assistant")).toBeTruthy();
    expect(page().queryByText(/my assistant/i)).toBeNull();
    expect(page().getByText("Agent")).toBeTruthy();
  });

  it("a viewer sees the conversation but cannot send", async () => {
    // Arrange
    const p = project("p1", { name: "payments", role: "viewer" });
    const f = mockFetch({
      ...routes(full({ projectId: "p1", role: "viewer", messages: [msg("a1", "assistant", "Read me")] })),
      ...shellRoutes(overview({ projects: [{ ...p, threads: [summary("t1", { projectId: "p1" })] }] }), me({ projects: [p] })),
      "GET /api/projects/p1/members": [],
    });
    // Act
    await renderApp("/t/t1");
    // Assert
    expect(await page().findByText("Read me")).toBeTruthy();
    expect((await page().findByPlaceholderText("You have read-only access")) as HTMLTextAreaElement).toBeTruthy();
    expect(page().queryByRole("button", { name: "Rename session" })).toBeNull();
    expect(f.find("POST", "/api/threads/t1/runs")).toHaveLength(0);
  });
});
