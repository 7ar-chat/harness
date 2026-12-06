import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockFetch, reply } from "@/test/fetch";
import { me, overview, project, shellRoutes, thread } from "@/test/fixtures";
import { renderApp } from "@/test/render";

const page = () => within(screen.getByRole("main"));

const routes = (role: "owner" | "member" | "viewer", threads = [thread("t1", { title: "Flaky test", status: "running" })]) => {
  const p = project("p1", { name: "payments", description: "The payments service", repoUrl: "https://github.com/acme/payments", defaultBranch: "main", role });
  return {
    ...shellRoutes(overview({ projects: [{ ...p, threads }] }), me({ projects: [p] })),
    "GET /api/projects/p1": p,
    "GET /api/projects/p1/members": [{ projectId: "p1", login: "alice", role, name: "Alice Doe", addedAt: "" }],
    "GET /api/projects/p1/github": reply(404),
    "GET /api/memory/stats": reply(404),
    "GET /api/memory": { entries: [], enabled: true },
    "GET /api/projects/p1/board": { columns: [] },
  };
};

/** Opens the explorer's project menu and returns the text of its entries. */
const openMenu = async () => {
  const trigger = await screen.findByRole("button", { name: "Project actions" });
  fireEvent.keyDown(trigger, { key: "Enter" });
  const menu = await screen.findByRole("menu");
  const items = within(menu).getAllByRole("menuitem").map((i) => i.textContent ?? "");
  fireEvent.keyDown(menu, { key: "Escape" });
  return items.join("|");
};

describe("ProjectPage", () => {
  it("renders the project with its sessions, repository and role", async () => {
    mockFetch(routes("owner"));
    await renderApp("/p/p1?tab=overview");
    expect(await screen.findByText("The payments service")).toBeTruthy();
    expect(screen.getByRole("link", { name: /github.com\/acme\/payments/ }).getAttribute("href")).toBe("https://github.com/acme/payments");
    // the project's name, role and branch live in the explorer header and the status bar, not in the tab
    expect(screen.getByRole("button", { name: /^Switch project/ }).textContent).toContain("payments");
    expect(within(screen.getByRole("contentinfo")).getByText(/acme\/payments · main/)).toBeTruthy();
    expect(screen.queryByRole("heading", { name: /payments/ })).toBeNull();
    expect((await page().findByRole("link", { name: /Flaky test/ })).getAttribute("href")).toBe("/#/t/t1");
  });

  it("says there are no sessions yet for a project without any", async () => {
    mockFetch(routes("owner", []));
    await renderApp("/p/p1?tab=overview");
    expect(await screen.findByText("No sessions yet", { selector: "div" })).toBeTruthy();
  });

  it("opens on the board: sessions as cards in their columns, with the pull request of the ones in review", async () => {
    const card = (threadId: string, title: string, extra = {}) => ({ threadId, title, status: "idle", updatedAt: "2026-11-04T10:00:00Z", ...extra });
    mockFetch({
      ...routes("owner"),
      "GET /api/projects/p1/board": {
        columns: [
          { id: "ready", title: "Ready", cards: [card("t1", "Explain the retry logic")] },
          { id: "running", title: "Running", cards: [card("t2", "Add rate limiting", { status: "running" })] },
          { id: "needs_you", title: "Needs you", cards: [card("t3", "Rename the table", { status: "waiting_input", why: "Which name do you prefer?", createdBy: "bob" })] },
          { id: "review", title: "In review", cards: [card("t4", "Fix login", { taskState: "review", prNumber: 12, prUrl: "https://github.com/acme/payments/pull/12" })] },
          { id: "done", title: "Done", cards: [] },
        ],
      },
    });
    await renderApp("/p/p1");
    const needs = await page().findByRole("region", { name: "Needs you" });
    expect(within(needs).getByRole("link", { name: /Rename the table/ }).getAttribute("href")).toBe("/#/t/t3");
    expect(within(needs).getByText("Which name do you prefer?")).toBeTruthy();
    // Every card says where it stands in the same words and who started it.
    const asked = within(within(needs).getByRole("link", { name: /Rename the table/ }));
    expect(asked.getByText("Needs you")).toBeTruthy();
    expect(asked.getByText("· bob")).toBeTruthy();
    expect(within(within(page().getByRole("region", { name: "In review" })).getByRole("link", { name: /Fix login/ })).getByText("In review")).toBeTruthy();
    const review = page().getByRole("region", { name: "In review" });
    expect(within(review).getByText("#12")).toBeTruthy();
    expect(within(page().getByRole("region", { name: "Running" })).getByRole("link", { name: /Add rate limiting/ })).toBeTruthy();
    expect(within(page().getByRole("region", { name: "Ready" })).getByRole("link", { name: /Explain the retry logic/ })).toBeTruthy();
  });

  it("gives owners the General settings view and writers a New session button; viewers get neither", async () => {
    mockFetch(routes("owner"));
    const owner = await renderApp("/p/p1?tab=members");
    await screen.findByRole("button", { name: /^Switch project/ });
    expect(await screen.findByRole("tab", { name: "General" })).toBeTruthy();
    expect(await openMenu()).toContain("New session");
    owner.unmount();

    mockFetch(routes("member"));
    const member = await renderApp("/p/p1?tab=members");
    await screen.findByRole("button", { name: /^Switch project/ });
    expect(await screen.findByRole("tab", { name: "Members" })).toBeTruthy();
    expect(screen.queryByRole("tab", { name: "General" })).toBeNull();
    expect(await openMenu()).toContain("New session");
    member.unmount();

    mockFetch(routes("viewer"));
    const { router } = await renderApp("/p/p1");
    await screen.findByRole("button", { name: /^Switch project/ });
    expect(screen.queryByRole("tab", { name: "General" })).toBeNull();
    // the Settings area opens a viewer on Members, never on the owners' General view
    expect(within(screen.getByRole("navigation", { name: "Project areas" })).getByRole("link", { name: "Settings" }).getAttribute("href")).toBe("/#/p/p1?tab=members");
    await router.navigate({ to: "/p/$projectId", params: { projectId: "p1" }, search: { tab: "settings" } });
    expect(await screen.findByRole("tab", { name: "Members" })).toBeTruthy();
    expect(screen.queryByLabelText("More repositories")).toBeNull();
    const viewer = await openMenu();
    expect(viewer).not.toContain("New session");
    expect(viewer).not.toContain("Import AGENTS.md");
    expect(viewer).toContain("Export MEMORY.md");
  });

  it("switching tab puts it in the URL", async () => {
    mockFetch(routes("owner"));
    const { router } = await renderApp("/p/p1");
    await screen.findByRole("button", { name: /^Switch project/ });
    fireEvent.click(within(screen.getByRole("navigation", { name: "Project areas" })).getByRole("link", { name: "Settings" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ tab: "settings" }));
    fireEvent.click(await screen.findByRole("tab", { name: "Members" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ tab: "members" }));
    expect(screen.getByRole("tab", { name: "Members", selected: true })).toBeTruthy();
    expect(await screen.findByText("Alice Doe")).toBeTruthy();
  });

  it("maps the old tabs to the new areas: ?tab=members opens Settings, Members", async () => {
    mockFetch(routes("owner"));
    await renderApp("/p/p1?tab=members");
    const areas = within(await screen.findByRole("navigation", { name: "Project areas" }));
    expect(areas.getByRole("link", { name: "Settings" }).getAttribute("aria-current")).toBe("page");
    expect(await screen.findByRole("tab", { name: "Members", selected: true })).toBeTruthy();
    expect(await screen.findByText("Alice Doe")).toBeTruthy();
  });

  it("shows 'Not found' without a retry button for a project that does not exist or is not yours", async () => {
    mockFetch({ ...routes("owner"), "GET /api/projects/p1": reply(404, { error: { code: "not_found", message: "nope" } }) });
    await renderApp("/p/p1");
    expect(await screen.findByText("Not found")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });

  it("shows an access message for 403 and a retry for a server error", async () => {
    mockFetch({ ...routes("owner"), "GET /api/projects/p1": reply(403, { error: { code: "forbidden", message: "no" } }) });
    const a = await renderApp("/p/p1");
    expect(await screen.findByText("You do not have access to this")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
    a.unmount();

    mockFetch({ ...routes("owner"), "GET /api/projects/p1": reply(500, { error: { code: "internal", message: "kaboom" } }) });
    await renderApp("/p/p1");
    const alert = await screen.findByText("kaboom");
    expect(within(alert.parentElement!).getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("links several repositories to one project: shows them and saves the list from the settings", async () => {
    const p = project("p1", { name: "payments", repoUrl: "https://github.com/acme/payments", defaultBranch: "main", role: "owner", extraRepos: ["https://github.com/acme/web"] });
    const f = mockFetch({ ...routes("owner"), "GET /api/projects/p1": p, "PATCH /api/projects/p1": p });
    const { router } = await renderApp("/p/p1?tab=overview");
    expect(await screen.findByRole("link", { name: /github.com\/acme\/web/ })).toBeTruthy();
    await router.navigate({ to: "/p/$projectId", params: { projectId: "p1" }, search: { tab: "settings" } });
    const box = (await screen.findByLabelText("More repositories")) as HTMLTextAreaElement;
    expect(box.value).toBe("https://github.com/acme/web");
    fireEvent.change(box, { target: { value: "https://github.com/acme/web\nhttps://github.com/acme/docs" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(f.find("PATCH", "/api/projects/p1")).toHaveLength(1));
    expect((f.find("PATCH", "/api/projects/p1")[0]?.body as { extraRepos: string[] }).extraRepos).toEqual(["https://github.com/acme/web", "https://github.com/acme/docs"]);
  });

  it("lets an owner choose what may be approved from a chat, safe by default, each level explained", async () => {
    const p = project("p1", { name: "payments", role: "owner" });
    const f = mockFetch({ ...routes("owner"), "GET /api/projects/p1": p, "PATCH /api/projects/p1": { ...p, remoteApprovals: "none" } });
    await renderApp("/p/p1?tab=settings");
    const group = within((await screen.findByText("Approvals from a chat")).closest("fieldset")!);
    const radio = (name: RegExp) => group.getByRole("radio", { name }) as HTMLInputElement;
    expect(radio(/^Safe \(default\)/).checked).toBe(true);
    expect(radio(/^None/).checked).toBe(false);
    expect(group.getByText(/pushes, secrets, network, publishing, destructive commands and budgets stay in the web/)).toBeTruthy();
    expect(group.getByText(/"always" approvals and merges, which are web-only in every setting/)).toBeTruthy();
    expect(group.getByText(/every approval, gate, retry, budget and merge waits for the web/)).toBeTruthy();
    fireEvent.click(radio(/^None/));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(f.find("PATCH", "/api/projects/p1")).toHaveLength(1));
    expect((f.find("PATCH", "/api/projects/p1")[0]?.body as { remoteApprovals: string }).remoteApprovals).toBe("none");
  });

  it("shows the project's stored remote-approval level", async () => {
    const p = project("p1", { name: "payments", role: "owner", remoteApprovals: "all" });
    mockFetch({ ...routes("owner"), "GET /api/projects/p1": p });
    await renderApp("/p/p1?tab=settings");
    const group = within((await screen.findByText("Approvals from a chat")).closest("fieldset")!);
    await waitFor(() => expect((group.getByRole("radio", { name: /^All/ }) as HTMLInputElement).checked).toBe(true));
  });
});
