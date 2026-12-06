import { QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Connector, SupervisorSettings } from "@/api/types";
import { mockFetch } from "@/test/fetch";
import { newQueryClient } from "@/test/render";
import { SupervisorSettingsBar } from "./WatcherSettings";

const base: SupervisorSettings = { watch: true, stuckMinutes: 10, digest: "immediate", digestHour: 9, timezone: "Europe/Paris", quietFrom: 0, quietTo: 0 };
const linked: Connector[] = [
  { kind: "github", configured: true, connected: true, account: "alice-gh" },
  { kind: "telegram", configured: true, connected: true, account: "111", label: "@alice" },
  { kind: "slack", configured: true, connected: true, account: "U0ALICE", label: "Alice A" },
];

/** Renders the bar over a settings document that PUT replaces, as the server does. */
function setup(initial: Partial<SupervisorSettings> = {}, connectors: Connector[] = linked) {
  let current: SupervisorSettings = { ...base, ...initial };
  const f = mockFetch({
    "GET /api/supervisor/settings": () => current,
    "PUT /api/supervisor/settings": (c: { body: unknown }) => (current = c.body as SupervisorSettings),
    "GET /api/connectors": connectors,
  });
  render(
    <QueryClientProvider client={newQueryClient()}>
      <SupervisorSettingsBar />
    </QueryClientProvider>,
  );
  const puts = () => f.find("PUT", "/api/supervisor/settings").map((c) => c.body as SupervisorSettings);
  return { puts };
}

describe("SupervisorSettingsBar", () => {
  it("shows the chats the watcher's batches reach", async () => {
    setup();
    const line = await screen.findByText(/Also sent to:/);
    expect(line.textContent).toBe("Also sent to: Telegram (@alice), Slack (Alice A). Reply there and your assistant acts.");
  });

  it("says when no chat is linked, with where to link one", async () => {
    setup({}, [{ kind: "telegram", configured: true, connected: false }]);
    const link = await screen.findByRole("link", { name: "Link Telegram or Slack" });
    expect(link.getAttribute("href")).toBe("/#/connectors");
    expect(screen.getByText(/no chat is linked/)).toBeTruthy();
  });

  it("saves the digest: hourly, or daily at an hour, in the user's time zone", async () => {
    const { puts } = setup();
    const digest = (await screen.findByLabelText("Digest")) as HTMLSelectElement;
    expect(digest.value).toBe("immediate");
    expect(screen.getByText("(Europe/Paris)")).toBeTruthy();
    expect(screen.queryByLabelText("Digest hour")).toBeNull();

    fireEvent.change(digest, { target: { value: "hourly" } });
    await waitFor(() => expect(puts().at(-1)?.digest).toBe("hourly"));

    fireEvent.change(screen.getByLabelText("Digest"), { target: { value: "daily" } });
    const hour = (await screen.findByLabelText("Digest hour")) as HTMLSelectElement;
    expect(hour.value).toBe("9");
    fireEvent.change(hour, { target: { value: "18" } });
    await waitFor(() => expect(puts().at(-1)).toEqual({ ...base, digest: "daily", digestHour: 18 }));
  });

  it("keeps both quiet hours when they are changed back to back, before the first save comes back", async () => {
    const { puts } = setup({ quietFrom: 22, quietTo: 7 });
    const from = (await screen.findByLabelText("Quiet from")) as HTMLSelectElement;
    const until = screen.getByLabelText("Quiet until") as HTMLSelectElement;
    fireEvent.change(from, { target: { value: "23" } });
    fireEvent.change(until, { target: { value: "6" } });
    await waitFor(() => expect(puts().at(-1)).toMatchObject({ quietFrom: 23, quietTo: 6 }));
    await waitFor(() => expect((screen.getByLabelText("Quiet from") as HTMLSelectElement).value).toBe("23"));
    expect((screen.getByLabelText("Quiet until") as HTMLSelectElement).value).toBe("6");
  });

  it("fills in the browser's time zone when none is stored", async () => {
    const { puts } = setup({ timezone: "" });
    fireEvent.change(await screen.findByLabelText("Digest"), { target: { value: "hourly" } });
    await waitFor(() => expect(puts()).toHaveLength(1));
    expect(puts()[0]?.timezone).toBe(Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC");
  });

  it("turns quiet hours on (22:00 to 07:00) and moves them", async () => {
    const { puts } = setup();
    fireEvent.click(await screen.findByRole("switch", { name: "Quiet hours" }));
    await waitFor(() => expect(puts().at(-1)).toMatchObject({ quietFrom: 22, quietTo: 7 }));
    const until = (await screen.findByLabelText("Quiet until")) as HTMLSelectElement;
    fireEvent.change(until, { target: { value: "8" } });
    await waitFor(() => expect(puts().at(-1)).toMatchObject({ quietFrom: 22, quietTo: 8 }));
    fireEvent.click(screen.getByRole("switch", { name: "Quiet hours" }));
    await waitFor(() => expect(puts().at(-1)).toMatchObject({ quietFrom: 0, quietTo: 0 }));
  });

  it("hides the delivery settings while the watcher is off, and turns it on", async () => {
    const { puts } = setup({ watch: false });
    const sw = await screen.findByRole("switch", { name: "Watch my sessions for me" });
    expect(screen.queryByLabelText("Digest")).toBeNull();
    expect(screen.queryByText(/Also sent to/)).toBeNull();
    fireEvent.click(sw);
    await waitFor(() => expect(puts().at(-1)?.watch).toBe(true));
    expect(await screen.findByLabelText("Digest")).toBeTruthy();
  });
});
