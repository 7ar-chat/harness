import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { filterIssues, type IntakeIssue, type IntakeList } from "@/api/intake";
import { TooltipProvider } from "@/components/ui/tooltip";
import { mockFetch, reply, type Call } from "@/test/fetch";
import { conflict } from "@/test/work";
import { newQueryClient } from "@/test/render";
import { IntakePanel } from "./Intake";

const days = (n: number) => new Date(Date.now() - n * 86_400_000).toISOString();

const gh: IntakeIssue = {
  source: "github:acme/api", kind: "github_issue", repo: "acme/api", number: 1, ref: "#1", title: "Crash on start", body: "stack trace",
  url: "https://github.com/acme/api/issues/1", author: "zed", labels: ["bug"], createdAt: days(3),
  requirementId: "r1", requirementStatus: "in_progress", threadIds: ["t0"],
};
const lin: IntakeIssue = {
  source: "linear", kind: "linear_issue", repo: "acme", id: "ENG-7", ref: "ENG-7", title: "Slow search", body: "p99 is 4s",
  url: "https://linear.app/acme/issue/ENG-7", author: "ann", labels: ["perf"], createdAt: days(1),
};
const list: IntakeList = {
  sources: [
    { id: "github:acme/api", kind: "github", label: "acme/api", count: 1 },
    { id: "linear", kind: "linear", label: "Linear · ENG", count: 1 },
    { id: "jira", kind: "jira", label: "Jira · PROJ", count: 0, error: "Jira refused the credentials." },
  ],
  issues: [lin, gh],
};

const project = (role: string) => ({ id: "p1", name: "api", role, createdBy: "alice", createdAt: days(10), updatedAt: days(10) });

function renderPanel(routes: Record<string, unknown>) {
  const m = mockFetch(routes);
  const root = createRootRoute({ component: () => <Outlet /> });
  const home = createRoute({ getParentRoute: () => root, path: "/", component: () => <IntakePanel projectId="p1" /> });
  const thread = createRoute({ getParentRoute: () => root, path: "/t/$threadId", component: function T() { return <p>session {thread.useParams().threadId}</p>; } });
  const proj = createRoute({ getParentRoute: () => root, path: "/p/$projectId", component: () => <p>project page</p> });
  const router = createRouter({ routeTree: root.addChildren([home, thread, proj]), history: createMemoryHistory({ initialEntries: ["/"] }) });
  render(
    <QueryClientProvider client={newQueryClient()}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return { m, router };
}

const base = (role: string, extra: Record<string, unknown> = {}) => ({
  "GET /api/projects/p1": project(role),
  "GET /api/projects/p1/intake": list,
  "GET /api/projects/p1/intake/linear": { kind: "linear", connected: true, available: true, team: "ENG", hasToken: true },
  "GET /api/projects/p1/intake/jira": { kind: "jira", connected: false, available: true },
  ...extra,
});

describe("IntakePanel", () => {
  it("lists issues newest first with labels, author, age and the linked badge, and reports a failing source", async () => {
    renderPanel(base("member"));
    const rows = await screen.findAllByTestId("intake-issue");
    expect(rows).toHaveLength(2);
    expect(rows[0]!.textContent).toContain("Slow search");
    const crash = within(rows[1]!);
    expect(crash.getByText("bug")).toBeTruthy();
    expect(crash.getByText(/Linked · In progress/)).toBeTruthy();
    expect(rows[1]!.textContent).toContain("by zed");
    expect(rows[1]!.textContent).toContain("3 days ago");
    expect(rows[1]!.textContent).toContain("1 session");
    expect(within(rows[0]!).queryByText(/Linked/)).toBeNull();
    expect((await screen.findByRole("alert")).textContent).toContain("Jira refused the credentials.");
    // a member sees no tracker settings
    expect(screen.queryByRole("button", { name: "Linear settings" })).toBeNull();
  });

  it("filters by source and searches", async () => {
    renderPanel(base("member"));
    await screen.findAllByTestId("intake-issue");
    const group = within(screen.getByRole("group", { name: "Source" }));
    fireEvent.click(group.getByRole("button", { name: /Linear · ENG/ }));
    expect(screen.getAllByTestId("intake-issue")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull(); // the failing Jira is not this source
    fireEvent.click(group.getByRole("button", { name: /All/ }));
    fireEvent.change(screen.getByLabelText("Search issues"), { target: { value: "stack" } });
    const rows = screen.getAllByTestId("intake-issue");
    expect(rows).toHaveLength(1);
    expect(rows[0]!.textContent).toContain("Crash on start");
    fireEvent.change(screen.getByLabelText("Search issues"), { target: { value: "nothing like this" } });
    expect(await screen.findByText("No matching issues")).toBeTruthy();
  });

  it("investigates an issue and opens the new session", async () => {
    const { m, router } = renderPanel(base("member", { "POST /api/projects/p1/intake/investigate": reply(201, { requirementId: "r2", sessionId: "t9", created: true }) }));
    fireEvent.click(await screen.findByRole("button", { name: "Investigate ENG-7" }));
    expect(await screen.findByText("session t9")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/t/t9");
    expect(m.find("POST", "/api/projects/p1/intake/investigate")[0]?.body).toEqual({
      kind: "linear_issue", repo: "acme", id: "ENG-7", title: "Slow search", body: "p99 is 4s", url: "https://linear.app/acme/issue/ENG-7", author: "ann", labels: ["perf"],
    });
  });

  it("investigates through a factory task and opens it in the Tasks tab", async () => {
    const { router } = renderPanel(base("member", { "POST /api/projects/p1/intake/investigate": reply(201, { requirementId: "r2", taskId: "k9", created: true }) }));
    fireEvent.click(await screen.findByRole("button", { name: "Investigate ENG-7" }));
    expect(await screen.findByText("project page")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/p/p1");
    expect(router.state.location.search).toEqual({ tab: "tasks", task: "k9" });
  });

  it("shows the related work found before investigating; Create anyway investigates with the token", async () => {
    const { m } = renderPanel(base("member", {
      "POST /api/projects/p1/intake/investigate": (c: Call) => ((c.body as { acknowledged?: string }).acknowledged ? reply(201, { requirementId: "r2", sessionId: "t9", created: false }) : conflict()),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Investigate ENG-7" }));
    const rel = within(await screen.findByRole("dialog", { name: "Related work found" }));
    expect(rel.getByText("Bob's task, running for 2h")).toBeTruthy();
    fireEvent.click(rel.getByRole("button", { name: "Create anyway" }));
    expect(await screen.findByText("session t9")).toBeTruthy();
    expect((m.find("POST", "/api/projects/p1/intake/investigate")[1]?.body as { acknowledged?: string }).acknowledged).toBe("tok-1");
  });

  it("hides Investigate from a viewer", async () => {
    renderPanel(base("viewer"));
    await screen.findAllByTestId("intake-issue");
    await waitFor(() => expect(screen.queryByRole("button", { name: /Investigate/ })).toBeNull());
  });

  it("shows the empty state when the project has no source", async () => {
    renderPanel(base("owner", { "GET /api/projects/p1/intake": { sources: [], issues: [] } }));
    expect(await screen.findByText("No issue sources yet")).toBeTruthy();
  });

  it("shows an error with a retry when the list cannot be read", async () => {
    renderPanel(base("member", { "GET /api/projects/p1/intake": reply(500, { error: { code: "internal", message: "boom" } }) }));
    expect(await screen.findByText("Something went wrong")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("lets the owner connect Jira without ever showing the token again", async () => {
    const { m } = renderPanel(base("owner", { "PUT /api/projects/p1/intake/jira": { kind: "jira", connected: true, available: true, project: "PROJ", hasToken: true } }));
    expect(await screen.findByRole("button", { name: "Linear settings" })).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Connect Jira" }));
    const dialog = within(await screen.findByRole("dialog"));
    const submit = dialog.getByRole("button", { name: "Connect" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    fireEvent.change(dialog.getByLabelText("Site address"), { target: { value: "https://acme.atlassian.net" } });
    fireEvent.change(dialog.getByLabelText("Project key"), { target: { value: "PROJ" } });
    fireEvent.change(dialog.getByLabelText(/Account email/), { target: { value: "me@acme.test" } });
    fireEvent.change(dialog.getByLabelText("API token"), { target: { value: "s3cret" } });
    fireEvent.click(submit);
    await waitFor(() => expect(m.find("PUT", "/api/projects/p1/intake/jira")).toHaveLength(1));
    expect(m.find("PUT", "/api/projects/p1/intake/jira")[0]?.body).toEqual({ baseUrl: "https://acme.atlassian.net", email: "me@acme.test", token: "s3cret", project: "PROJ", jql: "" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(document.body.textContent).not.toContain("s3cret");
  });
});

describe("filterIssues", () => {
  it("matches every word across ref, title, body, author and labels", () => {
    expect(filterIssues([gh, lin], "all", "perf ann")).toEqual([lin]);
    expect(filterIssues([gh, lin], "all", "#1")).toEqual([gh]);
    expect(filterIssues([gh, lin], "github:acme/api", "")).toEqual([gh]);
    expect(filterIssues([gh, lin], "all", "")).toHaveLength(2);
  });
});
