import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ApiError } from "@/api/client";
import { relatedOf, workRoute } from "@/api/work";
import { mockFetch } from "@/test/fetch";
import { related } from "@/test/work";
import { newQueryClient } from "@/test/render";
import { RelatedWorkDialog } from "./RelatedWork";

function renderDialog(props: Partial<Parameters<typeof RelatedWorkDialog>[0]> & { routes?: Record<string, unknown> }) {
  const m = mockFetch(props.routes ?? {});
  const onCreateAnyway = vi.fn();
  const onClose = vi.fn();
  const root = createRootRoute({ component: () => <Outlet /> });
  const home = createRoute({
    getParentRoute: () => root,
    path: "/",
    component: () => <RelatedWorkDialog result={related} text="Add a dark theme" onCreateAnyway={onCreateAnyway} onClose={onClose} {...props} />,
  });
  const router = createRouter({ routeTree: root.addChildren([home]), history: createMemoryHistory({ initialEntries: ["/"] }) });
  render(
    <QueryClientProvider client={newQueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { m, onCreateAnyway, onClose };
}

describe("RelatedWorkDialog", () => {
  it("lists each related item with its relation, why, owner and a link to open it", async () => {
    renderDialog({});
    const d = within(await screen.findByRole("dialog", { name: "Related work found" }));
    expect(d.getByText("Someone is already working on this.", { exact: false })).toBeTruthy();
    const rows = within(d.getByRole("list", { name: "Related work" })).getAllByRole("listitem");
    expect(rows).toHaveLength(4);
    expect(within(rows[0]!).getByText("Already running")).toBeTruthy();
    expect(within(rows[0]!).getByText("Bob's task, running for 2h")).toBeTruthy();
    expect(within(rows[0]!).getByText("Owner: bob")).toBeTruthy();
    expect(within(rows[0]!).getByRole("link", { name: "Open it" }).getAttribute("href")).toBe("/p/p1?tab=tasks&task=t1");
    expect(within(rows[1]!).getByText("Done")).toBeTruthy();
    expect(within(rows[1]!).getByText(/merged in #112/)).toBeTruthy();
    expect(within(rows[2]!).getByText("Decided against")).toBeTruthy();
    expect(within(rows[2]!).getByText("No theming before 2.0.")).toBeTruthy();
    expect(within(rows[3]!).getByText("Similar")).toBeTruthy();
    // Only running work can be added to.
    expect(within(rows[0]!).getByRole("button", { name: "Add to it" })).toBeTruthy();
    expect(within(rows[1]!).queryByRole("button", { name: "Add to it" })).toBeNull();
    expect(within(rows[3]!).queryByRole("button", { name: "Add to it" })).toBeNull();
  });

  it("adds the text to the running item", async () => {
    const { m, onClose } = renderDialog({ routes: { "POST /api/work/task/t1/act": { kind: "task", id: "t1" } } });
    const d = within(await screen.findByRole("dialog"));
    fireEvent.click(d.getByRole("button", { name: "Add to it" }));
    await waitFor(() => expect(m.find("POST", "/api/work/task/t1/act")).toHaveLength(1));
    expect(m.find("POST", "/api/work/task/t1/act")[0]?.body).toEqual({ kind: "steer", text: "Add a dark theme" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  it("creates anyway with the check's token", async () => {
    const { onCreateAnyway } = renderDialog({});
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Create anyway" }));
    expect(onCreateAnyway).toHaveBeenCalledWith("tok-1");
  });
});

describe("relatedOf and workRoute", () => {
  it("reads the check's result from a 409 related_work only", () => {
    expect(relatedOf(new ApiError(409, "related_work", "x", undefined, { related }))).toEqual(related);
    expect(relatedOf(new ApiError(409, "conflict", "x", undefined, { related }))).toBeUndefined();
    expect(relatedOf(new Error("x"))).toBeUndefined();
  });
  it("turns an absolute item URL into the app's route", () => {
    expect(workRoute("https://h.example/#/t/abc")).toBe("/t/abc");
    expect(workRoute("/t/abc")).toBe("/t/abc");
  });
});
