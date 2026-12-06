import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { AccessToken } from "@/api/types";
import { mockFetch } from "@/test/fetch";
import { shellRoutes } from "@/test/fixtures";
import { renderApp } from "@/test/render";
import { setupSnippets } from "./access-tokens";

const T = "2026-03-01T10:00:00Z";
const tok = (id: string, name: string, extra: Partial<AccessToken> = {}): AccessToken => ({ id, name, hint: "7ar_pat_abcd", createdAt: T, active: true, ...extra });
const SECRET = "7ar_pat_" + "x".repeat(43);
const URL = "https://7ar.example.com/mcp";

const routes = (extra: Record<string, unknown> = {}) => ({
  ...shellRoutes(),
  "GET /api/me/tokens": { tokens: [tok("tok_1", "laptop", { lastUsedAt: T }), tok("tok_2", "old", { active: false, revokedAt: T })], mcpUrl: URL },
  ...extra,
});

const card = async () => within((await screen.findByText(/Connect an MCP client/)).closest("[data-slot=card]") as HTMLElement);

describe("setupSnippets", () => {
  it("fills in the endpoint and the token for each client", () => {
    const s = setupSnippets(URL, "SECRET");
    expect(s.claudeCode).toBe(`claude mcp add --transport http 7ar ${URL} --header "Authorization: Bearer SECRET"`);
    expect(JSON.parse(s.generic)).toEqual({ mcpServers: { "7ar": { type: "http", url: URL, headers: { Authorization: "Bearer SECRET" } } } });
    expect(JSON.parse(s.claudeDesktop).mcpServers["7ar"].env.AUTH_HEADER).toBe("Bearer SECRET");
  });
});

describe("the access tokens card in the profile", () => {
  it("lists the tokens, active first, and revokes one", async () => {
    const f = mockFetch(routes({ "DELETE /api/me/tokens/tok_1": null }));
    await renderApp("/profile");
    const list = await screen.findByRole("list", { name: "Access tokens" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(within(rows[0]!).getByText("laptop")).toBeTruthy();
    expect(within(rows[1]!).getByText("revoked")).toBeTruthy();
    expect(within(rows[1]!).queryByRole("button", { name: /Revoke/ })).toBeNull();

    fireEvent.click(within(rows[0]!).getByRole("button", { name: "Revoke laptop" }));
    await waitFor(() => expect(f.find("DELETE", "/api/me/tokens/tok_1")).toHaveLength(1));
  });

  it("creates a token, shows it once with a copy button, and puts it in the setups", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const f = mockFetch(routes({ "POST /api/me/tokens": { ...tok("tok_3", "Claude Desktop"), token: SECRET } }));
    await renderApp("/profile");
    const c = await card();
    expect(c.getByLabelText("Claude Code setup").textContent).toContain("Bearer <your token>");

    const create = c.getByRole("button", { name: /Create token/ }) as HTMLButtonElement;
    expect(create.disabled).toBe(true);
    fireEvent.change(c.getByLabelText("Token name"), { target: { value: "Claude Desktop" } });
    fireEvent.change(c.getByLabelText("Expires"), { target: { value: "30" } });
    fireEvent.click(create);

    await waitFor(() => expect(f.find("POST", "/api/me/tokens")).toHaveLength(1));
    expect(f.find("POST", "/api/me/tokens")[0]!.body).toEqual({ name: "Claude Desktop", expiresInDays: 30 });
    const shown = (await c.findByLabelText("New token")) as HTMLInputElement;
    expect(shown.value).toBe(SECRET);
    expect(c.getByText(/not shown again/)).toBeTruthy();
    expect(c.getByLabelText("Claude Code setup").textContent).toBe(`claude mcp add --transport http 7ar ${URL} --header "Authorization: Bearer ${SECRET}"`);

    fireEvent.click(c.getByRole("button", { name: "Copy the new token" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(SECRET));
  });

  it("sends no expiry for a token that never expires", async () => {
    const f = mockFetch(routes({ "POST /api/me/tokens": { ...tok("tok_3", "ci"), token: SECRET } }));
    await renderApp("/profile");
    const c = await card();
    fireEvent.change(c.getByLabelText("Token name"), { target: { value: "ci" } });
    fireEvent.change(c.getByLabelText("Expires"), { target: { value: "0" } });
    fireEvent.click(c.getByRole("button", { name: /Create token/ }));
    await waitFor(() => expect(f.find("POST", "/api/me/tokens")).toHaveLength(1));
    expect(f.find("POST", "/api/me/tokens")[0]!.body).toEqual({ name: "ci" });
  });

  it("is hidden on a server without tokens", async () => {
    const r = routes();
    delete (r as Record<string, unknown>)["GET /api/me/tokens"];
    mockFetch(r);
    await renderApp("/profile");
    expect(await screen.findByRole("heading", { name: "Account", level: 1 })).toBeTruthy();
    await waitFor(() => expect(screen.queryByText(/Connect an MCP client/)).toBeNull());
  });
});
