import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import type { OnboardingStatus } from "@/api/onboarding";
import { mockFetch, reply } from "@/test/fetch";
import { me, overview, project, shellRoutes, thread } from "@/test/fixtures";
import { renderApp } from "@/test/render";

const main = () => within(screen.getByRole("main"));
const wizard = () => within(main().getByRole("region", { name: "Set up 7ar" }));
const stored = () => JSON.parse(localStorage.getItem("7ar.onboarding.v1.alice") ?? "{}") as Record<string, unknown>;

const status = (extra: Partial<OnboardingStatus> = {}): OnboardingStatus => ({
  model: { configured: false, providers: [{ name: "openai" }, { name: "anthropic", keyFrom: "" }] },
  canConfigure: true,
  demo: true,
  demoRunnable: true,
  ...extra,
});
const configured = { configured: true, provider: "openai", model: "gpt-x", keySource: "env OPENAI_API_KEY", providers: [{ name: "openai" }] };

const withProject = () => {
  const p = project("p1", { name: "payments" });
  return { ...shellRoutes(overview({ projects: [{ ...p, threads: [thread("t1")] }] }), me({ projects: [p] })), "GET /api/projects/p1": p, "GET /api/memory/stats": reply(404) };
};

beforeEach(() => {
  localStorage.setItem("7ar.onboarding.force", "1");
  localStorage.setItem("7ar.onboarding.v1.alice", JSON.stringify({ welcomed: true }));
});

describe("first-run wizard", () => {
  it("walks a newcomer through connecting a provider: pick, paste a key, choose a model", async () => {
    // Arrange
    const m = mockFetch({
      ...shellRoutes(),
      "GET /api/onboarding": status(),
      "POST /api/onboarding/provider/models": { models: ["claude-a", "claude-b"] },
      "POST /api/onboarding/provider": { provider: "anthropic", model: "claude-a", restartNeeded: true, hint: "Restart the server with LLM_PROVIDER=anthropic to use it." },
    });
    await renderApp("/");
    const w = wizard();
    expect(await w.findByRole("button", { name: /Connect a model provider.*\(to do\)/ })).toBeTruthy();
    // the wizard takes the place of the empty state and of the checklist
    expect(main().queryByText("Create your first project")).toBeNull();
    expect(main().queryByRole("region", { name: "Getting started" })).toBeNull();

    // Act
    fireEvent.click(w.getByRole("radio", { name: "anthropic" }));
    fireEvent.change(w.getByLabelText("API key"), { target: { value: "sk-1" } });
    fireEvent.click(w.getByRole("button", { name: "Find models" }));
    await waitFor(() => expect((w.getByLabelText("Model") as HTMLInputElement).value).toBe("claude-a"));
    fireEvent.click(w.getByRole("button", { name: "Connect" }));

    // Assert
    await waitFor(() => expect(m.find("POST", "/api/onboarding/provider")).toHaveLength(2));
    expect(m.find("POST", "/api/onboarding/provider/models")[0]?.body).toEqual({ provider: "anthropic", apiKey: "sk-1" });
    expect(m.calls.find((c) => c.url === "/api/onboarding/provider")?.body).toEqual({ provider: "anthropic", apiKey: "sk-1", model: "claude-a" });
    // the next step opens, and the provider step is ticked with the restart hint one click back
    expect(await w.findByRole("heading", { name: "Create or import a project" })).toBeTruthy();
    fireEvent.click(w.getByRole("button", { name: /Connect a model provider.*\(done\)/ }));
    expect(w.getByRole("status").textContent).toContain("LLM_PROVIDER=anthropic");
  });

  it("skips the provider step for someone who may not configure the server", async () => {
    mockFetch({ ...shellRoutes(), "GET /api/onboarding": status({ canConfigure: false }) });
    await renderApp("/");
    const w = wizard();
    expect(await w.findByRole("heading", { name: "Create or import a project" })).toBeTruthy();
    expect(w.getByRole("button", { name: /Connect a model provider.*\(An administrator connects it\)/ })).toBeTruthy();
    expect(w.queryByLabelText("API key")).toBeNull();
  });

  it("opens the project dialog from the project step when a model is connected", async () => {
    mockFetch({ ...shellRoutes(), "GET /api/onboarding": status({ model: configured }) });
    await renderApp("/");
    const w = wizard();
    expect(await w.findByRole("button", { name: /Connect a model provider.*\(done\)/ })).toBeTruthy();
    fireEvent.click(w.getByRole("button", { name: "New project" }));
    expect(await screen.findByRole("dialog", { name: "New project" })).toBeTruthy();
  });

  it("stays away once there is a project and a connected model", async () => {
    mockFetch({ ...withProject(), "GET /api/onboarding": status({ model: configured }) });
    await renderApp("/");
    await main().findByRole("region", { name: "Getting started" });
    expect(main().queryByRole("region", { name: "Set up 7ar" })).toBeNull();
  });

  it("still shows for someone with projects when no model is connected", async () => {
    mockFetch({ ...withProject(), "GET /api/onboarding": status() });
    await renderApp("/");
    expect(await main().findByRole("region", { name: "Set up 7ar" })).toBeTruthy();
    expect(wizard().getByRole("button", { name: /Create or import a project.*\(done\)/ })).toBeTruthy();
  });

  it("seeds and starts the demo in one click and opens its run", async () => {
    // Arrange
    const m = mockFetch({
      ...shellRoutes(),
      "GET /api/onboarding": status({ model: configured }),
      "POST /api/onboarding/demo": reply(201, { project: project("dp", { name: "Demo project" }), workflow: { id: "w1", name: "Hello, approvals" }, created: true, run: { id: "r1" } }),
    });
    const { router } = await renderApp("/");
    const w = wizard();
    fireEvent.click(await w.findByRole("button", { name: /Run something/ }));

    // Act
    fireEvent.click(w.getByRole("button", { name: /Try the demo/ }));

    // Assert
    await waitFor(() => expect(router.state.location.pathname).toBe("/p/dp"));
    expect(m.find("POST", "/api/onboarding/demo")[0]?.body).toEqual({ start: true });
    expect(router.state.location.search).toMatchObject({ tab: "workflows", run: "r1" });
  });

  it("offers the demo from the provider step's way out: Run something needs no key", async () => {
    mockFetch({ ...shellRoutes(), "GET /api/onboarding": status() });
    await renderApp("/");
    const w = wizard();
    fireEvent.click(await w.findByRole("button", { name: "Skip for now" }));
    fireEvent.click(await w.findByRole("button", { name: "Skip for now" }));
    expect(await w.findByText(/Runs without an API key/)).toBeTruthy();
    // the sample needs a model: not offered while none is connected
    expect(w.queryByRole("button", { name: /Try it with a sample/ })).toBeNull();
  });

  it("can be dismissed for good, and the empty state comes back", async () => {
    mockFetch({ ...shellRoutes(), "GET /api/onboarding": status() });
    await renderApp("/");
    fireEvent.click(await wizard().findByRole("button", { name: "Dismiss setup" }));
    await waitFor(() => expect(main().queryByRole("region", { name: "Set up 7ar" })).toBeNull());
    expect(stored().wizardDismissed).toBe(true);
    expect(await main().findByText("Create your first project")).toBeTruthy();
  });

  it("works on a server without the onboarding routes: no provider step, no demo", async () => {
    mockFetch(shellRoutes());
    await renderApp("/");
    const w = wizard();
    expect(await w.findByRole("heading", { name: "Create or import a project" })).toBeTruthy();
    expect(w.queryByRole("button", { name: /Connect a model provider/ })).toBeNull();
    fireEvent.click(w.getByRole("button", { name: /Run something/ }));
    expect(w.queryByRole("button", { name: /Try the demo/ })).toBeNull();
    expect(w.getByRole("button", { name: /Start a session/ })).toBeTruthy();
    expect(w.getByRole("button", { name: /Try it with a sample/ })).toBeTruthy();
  });
});
