import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockFetch } from "@/test/fetch";
import { me, overview, project, shellRoutes, thread } from "@/test/fixtures";
import { renderApp } from "@/test/render";

const main = () => within(screen.getByRole("main"));

describe("Settings", () => {
  it("lists what is yours across projects as links to the existing pages, without Admin for a non-admin", async () => {
    mockFetch(shellRoutes());
    await renderApp("/settings");
    const list = within(await main().findByRole("list", { name: "Settings" }));
    const hrefs = list.getAllByRole("link").map((a) => a.getAttribute("href"));
    for (const to of ["/profile", "/schedules", "/references", "/connectors", "/capabilities", "/roles", "/memory"]) expect(hrefs).toContain(`/#${to}`);
    expect(hrefs).not.toContain("/#/admin");
  });

  it("adds Admin for an admin, and opens a page from its card", async () => {
    mockFetch(shellRoutes(overview(), me({ admin: true })));
    const { router } = await renderApp("/settings");
    const list = within(await main().findByRole("list", { name: "Settings" }));
    expect(list.getByRole("link", { name: /Admin/ }).getAttribute("href")).toBe("/#/admin");
    fireEvent.click(list.getByRole("link", { name: /Connectors/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/connectors"));
  });
});

describe("Sessions", () => {
  it("lists every session by project, the personal ones last, and filters by title", async () => {
    const o = overview({
      personal: [thread("s1", { title: "Scratch notes" })],
      projects: [{ ...project("pr", { name: "payments" }), threads: [thread("t1", { title: "Flaky test" }), thread("t2", { title: "Rename table" })] }],
    });
    mockFetch(shellRoutes(o));
    await renderApp("/sessions");
    const groups = await main().findAllByRole("region");
    expect(groups.map((g) => g.getAttribute("aria-label"))).toEqual(["payments", "Personal"]);
    expect(within(groups[1]!).getByRole("link", { name: /Scratch notes/ }).getAttribute("href")).toBe("/#/t/s1");
    fireEvent.change(main().getByLabelText("Filter sessions"), { target: { value: "flaky" } });
    await waitFor(() => expect(main().queryByRole("link", { name: /Rename table/ })).toBeNull());
    expect(main().getByRole("link", { name: /Flaky test/ })).toBeTruthy();
    expect(main().queryByRole("region", { name: "Personal" })).toBeNull();
  });
});
