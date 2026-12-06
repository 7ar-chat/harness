import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { toast } from "sonner";
import { describe, expect, it, vi } from "vitest";
import { mockFetch, reply } from "@/test/fetch";
import { me, overview, project, shellRoutes, thread } from "@/test/fixtures";
import { renderApp } from "@/test/render";

const iso = (minAgo: number) => new Date(Date.now() - minAgo * 60_000).toISOString();

describe("Dashboard", () => {
  it("invites you to create a project when you have nothing yet", async () => {
    // Arrange
    mockFetch(shellRoutes(overview()));
    // Act
    await renderApp("/");
    // Assert
    expect(await screen.findByText("Create your first project")).toBeTruthy();
    expect(screen.getByText("Nothing is running. Start a session from the sidebar.")).toBeTruthy();
    expect(screen.queryByText("Recent sessions")).toBeNull();
  });

  it("shows the server error with a retry that refetches", async () => {
    // Arrange
    let fail = true;
    mockFetch({ ...shellRoutes(), "GET /api/overview": () => (fail ? reply(500, { error: { code: "internal", message: "database is down" } }) : overview({ personal: [thread("t1", { title: "Back again" })] })) });
    await renderApp("/");
    expect(await screen.findByText("Something went wrong")).toBeTruthy();
    expect(screen.getByText("database is down")).toBeTruthy();
    // Act
    fail = false;
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    // Assert
    expect(await screen.findByText("Recent sessions")).toBeTruthy();
    expect(screen.getAllByText("Back again").length).toBeGreaterThan(0);
  });

  it("puts sessions that need you first, then recent idle ones, and hides the assistant thread", async () => {
    // Arrange
    const o = overview({
      personal: [thread("sv", { title: "Global agent", kind: "supervisor", status: "waiting_input" }), thread("p1", { title: "Scratch notes", updatedAt: iso(300) })],
      projects: [
        {
          ...project("pr", { name: "payments" }),
          threads: [
            thread("t-run", { title: "Running one", status: "running", updatedAt: iso(1) }),
            thread("t-fail", { title: "Failed one", status: "failed", updatedAt: iso(50) }),
            thread("t-appr", { title: "Approve one", status: "waiting_approval", pendingTool: "bash", updatedAt: iso(100) }),
            thread("t-ask", { title: "Question one", status: "waiting_input", pendingQuestion: "Which Go version?", updatedAt: iso(10) }),
            thread("t-idle", { title: "Old idle", updatedAt: iso(500) }),
          ],
        },
      ],
    });
    mockFetch(shellRoutes(o));
    // Act
    await renderApp("/");
    await screen.findByText("Running and waiting (4)");
    // Assert: the active section lists approval, question, failure, running in that order
    const active = screen.getByRole("region", { name: /Running and waiting/ });
    const links = within(active).getAllByRole("link").map((a) => a.textContent).filter((t) => t !== "Review");
    expect(links).toEqual(["Approve one", "Question one", "Failed one", "Running one"]);
    expect(within(active).getByText("bash")).toBeTruthy();
    expect(within(active).getByText("Which Go version?")).toBeTruthy();
    const recent = screen.getByRole("region", { name: "Recent sessions" });
    expect(within(recent).getAllByRole("link").map((a) => a.textContent)).toEqual(["Scratch notes", "Old idle"]);
    expect(screen.queryByText("Global agent", { selector: "a" })).toBeNull();
  });

  it("approving from a card fetches the pending approval, resumes the run and refreshes the overview", async () => {
    // Arrange
    const o = overview({ projects: [{ ...project("pr"), threads: [thread("t1", { title: "Needs ok", status: "waiting_approval", pendingTool: "bash" })] }] });
    const f = mockFetch({
      ...shellRoutes(o),
      "GET /api/threads/t1": { id: "t1", title: "Needs ok", messages: [], activeRun: null, pendingApproval: { id: "a1", toolName: "bash" }, pendingQuestion: null, status: "waiting_approval", createdAt: "", updatedAt: "" },
      "POST /api/threads/t1/resume": { id: "r2", threadId: "t1", status: "running" },
    });
    await renderApp("/");
    // Act
    fireEvent.click(await screen.findByRole("button", { name: /Approve/ }));
    // Assert
    await waitFor(() => expect(f.find("POST", "/api/threads/t1/resume")).toHaveLength(1));
    expect(f.find("POST", "/api/threads/t1/resume")[0]?.body).toEqual({ interruptId: "a1", reason: "tool_approval", decision: "approve", interactive: true });
    await waitFor(() => expect(f.find("GET", "/api/overview").length).toBeGreaterThan(1));
  });

  it("says so, and does not resume anything, when the approval is already gone", async () => {
    const o = overview({ projects: [{ ...project("pr"), threads: [thread("t1", { status: "waiting_approval" })] }] });
    const f = mockFetch({
      ...shellRoutes(o),
      "GET /api/threads/t1": { id: "t1", title: "x", messages: [], activeRun: null, pendingApproval: null, pendingQuestion: null, status: "idle", createdAt: "", updatedAt: "" },
    });
    const err = vi.spyOn(toast, "error").mockImplementation(() => "");
    await renderApp("/");
    fireEvent.click(await screen.findByRole("button", { name: /Deny/ }));
    await waitFor(() => expect(err).toHaveBeenCalledWith("Nothing to approve any more."));
    expect(f.find("POST", "/api/threads/t1/resume")).toHaveLength(0);
  });
});

describe("app shell", () => {
  it("picks the project in the switcher (with what waits elsewhere), lists the open project's sessions and links to all of them", async () => {
    const o = overview({
      personal: [thread("p1", { title: "Scratch notes", updatedAt: "2026-11-04T09:00:00Z" })],
      projects: [{ ...project("pr", { name: "payments" }), threads: [thread("t1", { title: "Flaky test", status: "waiting_approval" }), thread("t2", { title: "Done", status: "idle" })] }, { ...project("px", { name: "billing" }), threads: [] }],
    });
    const waiting = thread("t1", { title: "Flaky test", status: "waiting_approval" });
    mockFetch({
      ...shellRoutes(o, me({ projects: [project("pr", { name: "payments" })] })),
      "GET /api/projects/pr/members": [],
      "GET /api/needs-review": { tasks: [], gates: [], threads: [{ projectId: "pr", projectName: "payments", thread: waiting }], count: 1 },
    });
    await renderApp("/");
    const nav = within(await screen.findByRole("navigation", { name: "Explorer" }));
    expect((await screen.findByRole("button", { name: /^Switch project/ })).textContent).toContain("payments");
    // Home carries the count of everything waiting
    expect(within(nav.getByRole("link", { name: /^Home/ })).getByLabelText("1 waiting for you")).toBeTruthy();
    // the projects are not listed a second time under the switcher; what waits is in the open project, so nothing waits elsewhere
    expect(nav.queryByRole("region", { name: "Projects" })).toBeNull();
    expect(screen.queryByLabelText(/waiting in other spaces/)).toBeNull();
    // sessions live in their project: only the open project's, then View all of that project's sessions
    const recent = within(nav.getByRole("region", { name: "Sessions in payments" }));
    expect(recent.getByRole("link", { name: /Flaky test/ }).getAttribute("href")).toBe("/#/t/t1");
    expect(recent.queryByRole("link", { name: /Scratch notes/ })).toBeNull();
    expect(recent.getByRole("link", { name: "View all sessions" }).getAttribute("href")).toBe("/#/p/pr?tab=overview");
    // Workflows follows the project in context
    expect(nav.getByRole("link", { name: "Workflows" }).getAttribute("href")).toBe("/#/p/pr?tab=workflows");
    // the switcher lists every project with what waits in it, the personal space and New project
    fireEvent.click(screen.getByRole("button", { name: /^Switch project/ }));
    const sw = within(await screen.findByRole("dialog", { name: "Switch project" }));
    expect(sw.getByRole("option", { name: /payments.*1 waiting/ })).toBeTruthy();
    expect(sw.getByRole("option", { name: /billing/ })).toBeTruthy();
    expect(sw.getByRole("option", { name: /Personal space/ })).toBeTruthy();
    expect(sw.getByRole("option", { name: /New project/ })).toBeTruthy();
  });

  it("keeps a switch to the personal space made from a project page (the old project does not come back)", async () => {
    const o = overview({ personal: [thread("me1", { title: "Scratch notes" })], projects: [{ ...project("pr", { name: "payments" }), threads: [thread("t1", { title: "Flaky test" })] }] });
    mockFetch({ ...shellRoutes(o, me({ projects: [project("pr", { name: "payments" })] })), "GET /api/projects/pr/members": [] });
    const app = await renderApp("/p/pr");
    const sw = await screen.findByRole("button", { name: /^Switch project/ });
    expect(sw.textContent).toContain("payments");
    fireEvent.click(sw);
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Switch project" })).getByRole("option", { name: /Personal space/ }));
    await waitFor(() => expect(app.router.state.location.pathname).toBe("/"));
    await waitFor(() => expect(screen.getByRole("button", { name: /^Switch project/ }).textContent).toContain("Personal"));
    expect(await screen.findByRole("region", { name: "Personal sessions" })).toBeTruthy();
  });

  it("flags on the switcher what waits in a project that is not open", async () => {
    const o = overview({
      projects: [{ ...project("pr", { name: "payments" }), threads: [] }, { ...project("px", { name: "billing" }), threads: [thread("b1", { title: "Deploy", status: "waiting_approval" })] }],
    });
    mockFetch({
      ...shellRoutes(o, me({ projects: [project("pr", { name: "payments" })] })),
      "GET /api/projects/pr/members": [],
      "GET /api/needs-review": { tasks: [], gates: [], threads: [{ projectId: "px", projectName: "billing", thread: thread("b1", { title: "Deploy", status: "waiting_approval" }) }], count: 1 },
    });
    await renderApp("/p/pr");
    expect(await screen.findByLabelText("1 waiting in other spaces")).toBeTruthy();
  });

  it("shows the personal sessions in the personal space, capped at eight, and says how many there are in all", async () => {
    const many = Array.from({ length: 11 }, (_, i) => thread(`t${i}`, { title: `Session ${i}`, updatedAt: `2026-11-04T10:${String(10 + i)}:00Z` }));
    mockFetch(shellRoutes(overview({ personal: many })));
    await renderApp("/");
    const recent = within(await screen.findByRole("region", { name: "Personal sessions" }));
    expect((await recent.findAllByRole("link", { name: /Session \d/ }))).toHaveLength(8);
    expect(recent.getByRole("link", { name: /Session 10/ })).toBeTruthy(); // newest first
    expect(recent.getByRole("link", { name: "View all 11 sessions" })).toBeTruthy();
  });

  it("offers read-only members no 'new session' action", async () => {
    const o = overview({ projects: [{ ...project("pr", { name: "ro", role: "viewer" }), threads: [] }, { ...project("pw", { name: "rw", role: "member" }), threads: [] }] });
    mockFetch(shellRoutes(o));
    const a = await renderApp("/p/pw");
    const add = await screen.findByRole("button", { name: "New session in rw or personal" });
    fireEvent.keyDown(add, { key: "Enter" });
    const menu = within(await screen.findByRole("menu"));
    expect(menu.getByRole("menuitem", { name: "New session in rw" })).toBeTruthy();
    expect(menu.getByRole("menuitem", { name: "New personal session" })).toBeTruthy();
    a.unmount();
    await renderApp("/p/pr");
    await screen.findByRole("button", { name: /^Switch project/ });
    await waitFor(() => expect(screen.getByRole("button", { name: /^Switch project/ }).textContent).toContain("ro"));
    // a viewer's "+" only starts a personal session
    expect(screen.getByRole("button", { name: "New personal session" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^New session in / })).toBeNull();
  });

  it("opens each place it is sent to as a tab, focuses a known one, and closes tabs", async () => {
    const o = overview({ projects: [{ ...project("pr", { name: "payments" }), threads: [thread("t1", { title: "Flaky test" })] }] });
    mockFetch({ ...shellRoutes(o), "GET /api/projects/pr": project("pr", { name: "payments" }), "GET /api/threads/t1": { ...thread("t1"), messages: [], activeRun: null, pendingApproval: null, pendingQuestion: null } });
    const { router } = await renderApp("/");
    const strip = within(await screen.findByRole("tablist", { name: "Open editors" }));
    expect(strip.getByRole("tab", { name: "Home", selected: true })).toBeTruthy();
    fireEvent.click(screen.getByRole("link", { name: "Workflows" }));
    await waitFor(() => expect(strip.getByRole("tab", { name: "Workflows", selected: true })).toBeTruthy());
    expect(strip.getAllByRole("tab")).toHaveLength(2);
    fireEvent.click(within(screen.getByRole("navigation", { name: "Explorer" })).getByRole("link", { name: "Workflows" })); // focusing it again adds nothing
    expect(strip.getAllByRole("tab")).toHaveLength(2);
    // another view of the same area is the same tab: its title follows
    fireEvent.click(await screen.findByRole("tab", { name: "Recipes" }));
    await waitFor(() => expect(strip.getByRole("tab", { name: "Workflows · Recipes", selected: true })).toBeTruthy());
    expect(strip.getAllByRole("tab")).toHaveLength(2);
    fireEvent.click(strip.getByRole("tab", { name: "Home" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/"));
    fireEvent.click(strip.getByLabelText("Close Workflows · Recipes"));
    await waitFor(() => expect(strip.getAllByRole("tab")).toHaveLength(1));
  });

  it("keeps the recently used tabs mounted but hidden, one editor landmark, and drops the oldest beyond eight", async () => {
    mockFetch(shellRoutes());
    const { router } = await renderApp("/");
    const hidden = () => document.querySelectorAll('[aria-hidden="true"][inert]').length;
    await router.navigate({ href: "/settings" });
    await waitFor(() => expect(hidden()).toBe(1));
    expect(screen.getAllByRole("main")).toHaveLength(1); // only the shown tab is the landmark
    // the personal views are one tab ("Me"), so eight more places that differ
    const more = ["/references", "/profile", "/inbox", "/supervisor", "/help", "/p/pr?tab=board", "/p/pr?tab=insights", "/p/pr?tab=settings"];
    for (const [i, to] of more.entries()) {
      await router.navigate({ href: to });
      await waitFor(() => expect(hidden()).toBe(Math.min(i + 2, 7))); // eight are kept: seven hidden plus the shown one
    }
    await waitFor(() => expect(router.state.location.pathname).toBe("/p/pr"));
    expect(screen.getAllByRole("main")).toHaveLength(1);
  });
});
