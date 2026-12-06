// w: the work layer and the shell around it: the project switcher and the space-scoped sidebar, first-run exclusivity,
// Intake, access tokens and the MCP endpoint, the watcher and remote-approval settings, the "related work" check, the
// assistant on the work tools (cards, per-call confirmation) and accessibility / phone checks of those screens.
// Every scenario makes its own projects, so E2E_ONLY=w3,w4 runs alone.
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { axeScan, describe } from "./axe.mjs";

export async function runW(h) {
  const { problems, expectStatus, step, browser, base, post, api, visible, gone, poll, eq, watch, onboarded, T, fake } = h;
  const PHONE = { width: 390, height: 844 };
  const DESK = { width: 1440, height: 900 };

  const newCtx = async ({ size = DESK, seen = true, permissions } = {}) => {
    const c = await browser.newContext({ viewport: size, permissions, reducedMotion: "reduce", bypassCSP: true });
    c.on("page", watch);
    if (seen) await c.addInitScript(onboarded);
    // this person's server-side preferences belong to other scenarios: an empty document, nothing kept
    await c.route("**/api/me/preferences", (route) => route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ values: {} }) }));
    return c;
  };
  const dbg = async (pg, e) => {
    const f = path.join(os.tmpdir(), "harness-e2e-failures");
    fs.mkdirSync(f, { recursive: true });
    await pg.screenshot({ path: path.join(f, `w-debug-${Date.now()}.png`) }).catch(() => {});
    const body = await pg.locator("body").innerText().catch(() => "");
    e.message += `\n      page: ${pg.url()}\n      text: ${body.replace(/\s+/g, " ").slice(0, 700)}`;
  };
  const a11y = async (pg, label) => {
    await pg.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    await pg.waitForTimeout(400);
    const vs = await axeScan(pg);
    if (vs.length) throw new Error(describe(label, vs).join("\n"));
  };
  const noOverflow = async (pg, label) => {
    const w = await pg.evaluate(() => ({ sw: document.documentElement.scrollWidth, iw: window.innerWidth }));
    if (w.sw > w.iw + 1) throw new Error(`${label}: horizontal overflow (${w.sw} > ${w.iw})`);
  };
  // Each person may hold only a few live sandboxes: a scenario that ran an agent deletes its sessions when it is done.
  const drop = (id) => (id ? api(`/threads/${id}`, { method: "DELETE" }).catch(() => {}) : Promise.resolve());
  const dropTasks = async (pid) => {
    for (const t of await api(`/projects/${pid}/tasks?limit=50`).catch(() => [])) await drop(t.threadId);
  };
  const mcp = async (token, method, params, sid) => {
    const r = await fetch(`${base}/mcp`, {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", ...(token ? { Authorization: `Bearer ${token}` } : {}), ...(sid ? { "Mcp-Session-Id": sid } : {}) },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method, params }),
    });
    const text = await r.text();
    const data = /^data: (.*)$/m.exec(text)?.[1] ?? text;
    let body = null;
    try {
      body = JSON.parse(data);
    } catch {
      /* not json */
    }
    return { status: r.status, sid: r.headers.get("mcp-session-id"), body };
  };

  // ---- w1: the project switcher and a sidebar scoped to the open space --------------------------------------------
  await step("w1. Project switcher: the sidebar shows only the open space's sessions (no Projects section), switching never snaps back, waiting badges, Personal space, New project", async () => {
    const A = await post("/projects", { name: "W Alpha" });
    const B = await post("/projects", { name: "W Beta" });
    const tA = await post("/threads", { title: "W alpha session", projectId: A.id });
    const tB = await post("/threads", { title: "W beta waiting", projectId: B.id });
    const tP = await post("/threads", { title: "W personal session" });
    const c = await newCtx();
    const pg = await c.newPage();
    const nav = pg.getByRole("navigation", { name: "Explorer" });
    const switcher = pg.getByRole("button", { name: /Switch project/ }).first();
    const space = async () => ((await switcher.locator(".truncate").first().innerText()) || "").replace(/^Switch project:\s*/i, "").trim();
    const inSpace = async (name) => poll(async () => (await space()).startsWith(name), `the switcher shows ${name}`);
    const pick = async (name) => {
      await switcher.click();
      const dlg = pg.getByRole("dialog", { name: "Switch project" });
      await visible(dlg, "the switcher");
      await dlg.getByRole("option", { name: new RegExp(name) }).click();
      await gone(pg.getByRole("dialog", { name: "Switch project" }), "the switcher closed");
    };
    try {
      // an agent waits for an approval in Beta
      await pg.goto(`${base}/#/t/${tB.id}`);
      await visible(pg.getByRole("textbox", { name: "Message" }), "composer");
      await pg.getByRole("textbox", { name: "Message" }).fill("please run the script");
      await pg.getByRole("button", { name: "Send", exact: true }).click();
      await visible(pg.getByRole("alertdialog", { name: "Approval needed" }), "Beta's approval card");

      // deep link into Alpha: the space follows the page
      await pg.goto(`${base}/#/p/${A.id}?tab=overview`);
      await pg.reload();
      await inSpace("W Alpha");
      const sessions = nav.getByRole("region", { name: "Sessions in W Alpha" });
      await visible(sessions.getByText("W alpha session"), "Alpha's session in the sidebar");
      eq(await nav.getByText("W beta waiting").count(), 0, "Beta's session is not in Alpha's sidebar");
      eq(await nav.getByText("W personal session").count(), 0, "a personal session is not in Alpha's sidebar");
      eq(await nav.getByRole("region", { name: "Projects" }).count(), 0, "no Projects section");
      eq(await nav.getByText("Projects", { exact: true }).count(), 0, "no Projects heading");
      // Beta's approval shows as waiting in another space, and in the switcher
      await visible(pg.getByLabel(/waiting in other spaces/), "the other-spaces badge");
      await switcher.click();
      const dlg = pg.getByRole("dialog", { name: "Switch project" });
      await visible(dlg.getByRole("option", { name: /W Beta.*1 waiting/ }), "Beta's waiting badge in the switcher");
      await visible(dlg.getByRole("option", { name: /W Alpha.*current/ }), "Alpha is marked current");
      await visible(dlg.getByRole("option", { name: /Personal space/ }), "the Personal space entry");
      await visible(dlg.getByRole("option", { name: /New project/ }), "the New project entry");
      await a11y(pg, "w1 switcher");
      await pg.keyboard.press("Escape");
      await gone(pg.getByRole("dialog", { name: "Switch project" }), "the switcher closed with Escape");

      // switch to Beta: only Beta's sessions; it stays Beta (a late effect must not bring Alpha back)
      await pick("W Beta");
      await inSpace("W Beta");
      await visible(nav.getByRole("region", { name: "Sessions in W Beta" }).getByText("W beta waiting"), "Beta's session");
      eq(await nav.getByText("W alpha session").count(), 0, "Alpha's session is gone from Beta's sidebar");
      await pg.waitForTimeout(1500);
      eq(await space(), "W Beta", "still Beta after 1.5s");
      await pg.reload();
      await pg.waitForTimeout(800);
      eq((await space()).startsWith("W Beta"), true, "Beta after a reload");
      eq(new URL(pg.url()).hash.includes(`/p/${B.id}`), true, "the URL is Beta's project");

      // rapid back-and-forth ends where the last pick was
      await pick("W Alpha");
      await pick("W Beta");
      await pick("Personal space");
      await pick("W Alpha");
      await pg.waitForTimeout(1500);
      await inSpace("W Alpha");
      eq(new URL(pg.url()).hash.includes(`/p/${A.id}`), true, "the URL is Alpha's project after the last pick");

      // a deep link to a session of another space moves the space with it, a personal one goes to Personal
      await pg.goto(`${base}/#/t/${tB.id}`);
      await inSpace("W Beta");
      await pg.goto(`${base}/#/t/${tP.id}`);
      await inSpace("Personal");
      await visible(nav.getByRole("region", { name: "Personal sessions" }).getByText("W personal session"), "the personal session");
      eq(await nav.getByText("W beta waiting").count(), 0, "a project's session is not in the Personal sidebar");
      eq(await nav.getByText("W alpha session").count(), 0, "Alpha's session is not in the Personal sidebar");

      // New project…
      await switcher.click();
      await pg.getByRole("dialog", { name: "Switch project" }).getByRole("option", { name: /New project/ }).click();
      await visible(pg.getByRole("dialog").getByLabel("Name"), "the new project dialog");
      await pg.keyboard.press("Escape");
      // leave nothing waiting: approve Beta's call
      await pg.goto(`${base}/#/t/${tB.id}`);
      await pg.getByRole("alertdialog", { name: "Approval needed" }).getByRole("button", { name: "Approve", exact: true }).click();
      await visible(pg.getByText("The script finished."), "Beta's answer after approval");
      await poll(async () => ["idle", "done"].includes((await api(`/threads/${tB.id}`)).status), "Beta's run ends", 90000);
      await drop(tB.id);
      void tA;
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w2: first run: the wizard and the welcome never cover each other -----------------------------------------------
  await step("w2. First run: with no project the setup wizard shows and the Welcome dialog stays away; with a project the Welcome shows and the wizard does not", async () => {
    await post("/projects", { name: "W First run" });
    // a person without any project: the overview is answered without them
    const lonely = await newCtx({ seen: false });
    await lonely.route("**/api/overview", async (route) => {
      const r = await route.fetch();
      const j = await r.json();
      await route.fulfill({ response: r, json: { ...j, projects: [] } });
    });
    const pg = await lonely.newPage();
    try {
      await pg.goto(`${base}/#/`);
      await visible(pg.getByRole("region", { name: "Set up 7ar" }), "the setup wizard");
      await pg.waitForTimeout(1500);
      eq(await pg.getByRole("dialog", { name: "Welcome to 7ar" }).count(), 0, "no Welcome dialog over the wizard");
      await a11y(pg, "w2 wizard");
      await pg.getByRole("button", { name: "Dismiss setup" }).click();
      await gone(pg.getByRole("region", { name: "Set up 7ar" }), "the wizard dismissed");
      await pg.reload();
      await pg.waitForTimeout(1200);
      eq(await pg.getByRole("region", { name: "Set up 7ar" }).count(), 0, "the wizard stays dismissed");
      eq(await pg.getByRole("dialog", { name: "Welcome to 7ar" }).count(), 0, "dismissing the wizard also marks the welcome as seen");
    } finally {
      await lonely.close();
    }
    // a person with projects: the Welcome, no wizard
    const newcomer = await newCtx({ seen: false });
    const p2 = await newcomer.newPage();
    try {
      await p2.goto(`${base}/#/`);
      await visible(p2.getByRole("dialog", { name: "Welcome to 7ar" }), "the Welcome dialog");
      eq(await p2.getByRole("region", { name: "Set up 7ar" }).count(), 0, "no wizard when there is a project and a model");
    } catch (e) {
      await dbg(p2, e);
      throw e;
    } finally {
      await newcomer.close();
    }
  });

  // ---- w3: Intake ---------------------------------------------------------------------------------------------------
  await step("w3. Intake: the project's Intake view says there are no sources, and the Linear and Jira connections open and validate", async () => {
    const P = await post("/projects", { name: "W Intake" });
    const c = await newCtx();
    const pg = await c.newPage();
    try {
      await pg.goto(`${base}/#/p/${P.id}?tab=intake`);
      await pg.reload();
      const sec = pg.getByRole("region", { name: "Intake" });
      await visible(sec, "the Intake view");
      await visible(pg.getByText("No issue sources yet"), "the empty state");
      await a11y(pg, "w3 intake");
      await sec.getByRole("button", { name: "Connect Linear" }).click();
      const dlg = pg.getByRole("dialog", { name: "Connect Linear" });
      await visible(dlg, "the Linear dialog");
      eq(await dlg.getByRole("button", { name: "Connect", exact: true }).isDisabled(), true, "Connect needs a key");
      await dlg.getByLabel("API key").fill("lin_api_e2e");
      eq(await dlg.getByRole("button", { name: "Connect", exact: true }).isDisabled(), false, "Connect enabled with a key");
      await pg.keyboard.press("Escape");
      await gone(pg.getByRole("dialog"), "the dialog closed");
      await sec.getByRole("button", { name: "Connect Jira" }).click();
      const jd = pg.getByRole("dialog", { name: "Connect Jira" });
      await visible(jd, "the Jira dialog");
      eq(await jd.getByRole("button", { name: "Connect", exact: true }).isDisabled(), true, "Jira needs address, project and token");
      await pg.keyboard.press("Escape");
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w4: access tokens and the MCP endpoint ---------------------------------------------------------------------------
  await step("w4. Access tokens: created once and copyable, usable on /mcp (tools list and call), revoked and refused afterwards", async () => {
    const c = await newCtx({ permissions: ["clipboard-read", "clipboard-write"] });
    const pg = await c.newPage();
    try {
      await pg.goto(`${base}/#/profile`);
      await pg.reload();
      const card = pg.locator("div,section").filter({ has: pg.getByText("Access tokens · Connect an MCP client") }).last();
      await visible(pg.getByText("Access tokens · Connect an MCP client"), "the access tokens card");
      await pg.getByLabel("Token name").fill("W e2e token");
      await pg.getByLabel("Expires").selectOption({ label: "30 days" });
      await pg.getByRole("button", { name: "Create token" }).click();
      await visible(pg.getByText("Copy your new token now. It is not shown again."), "the one-time notice");
      const secret = await pg.getByRole("textbox", { name: "New token" }).inputValue();
      eq(secret.startsWith("7ar_pat_"), true, "a personal access token");
      eq((await pg.locator('pre[aria-label="Claude Code setup"]').innerText()).includes(secret), true, "the setup snippet carries the token");
      await pg.getByRole("button", { name: "Copy the new token" }).click();
      await visible(pg.getByText("Copied"), "the Copied toast");
      eq(await pg.evaluate(() => navigator.clipboard.readText()), secret, "the clipboard holds the token");
      await a11y(pg, "w4 tokens");
      void card;
      // the list shows it, never the secret again
      const row = pg.getByRole("list", { name: "Access tokens" }).getByRole("listitem", { name: "W e2e token" });
      await visible(row, "the token in the list");
      await pg.reload();
      await visible(pg.getByRole("list", { name: "Access tokens" }).getByRole("listitem", { name: "W e2e token" }), "the token after a reload");
      eq(await pg.getByRole("textbox", { name: "New token" }).count(), 0, "the secret is gone after a reload");
      eq((await pg.getByRole("main").innerText()).includes(secret), false, "the secret is nowhere on the page");

      // the endpoint: no token and a wrong token are refused; the token works
      eq((await mcp(null, "initialize", {})).status, 401, "no token");
      eq((await mcp("7ar_pat_nope", "initialize", {})).status, 401, "a wrong token");
      const init = await mcp(secret, "initialize", { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "e2e", version: "1" } });
      eq(init.status, 200, "initialize with the token");
      const sid = init.sid ?? undefined;
      await fetch(`${base}/mcp`, { method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", Authorization: `Bearer ${secret}`, ...(sid ? { "Mcp-Session-Id": sid } : {}) }, body: JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" }) });
      const list = await mcp(secret, "tools/list", {}, sid);
      const names = (list.body?.result?.tools ?? []).map((t) => t.name).sort();
      for (const n of ["act_on_work", "check_work", "create_work", "get_work", "list_projects", "list_work", "whats_waiting"]) eq(names.includes(n), true, `the tool ${n} is offered (got ${names})`);
      const P = await post("/projects", { name: "W MCP" });
      const call = await mcp(secret, "tools/call", { name: "list_projects", arguments: {} }, sid);
      eq(JSON.stringify(call.body).includes("W MCP"), true, "list_projects over MCP shows the project");
      void P;

      // revoke
      await pg.getByRole("button", { name: "Revoke W e2e token" }).click();
      await visible(pg.getByRole("listitem", { name: "W e2e token" }).getByText("revoked"), "the revoked badge");
      eq(await pg.getByRole("button", { name: "Revoke W e2e token" }).count(), 0, "no Revoke on a revoked token");
      await poll(async () => (await mcp(secret, "initialize", {})).status === 401, "the revoked token is refused");
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w5: the watcher's settings ---------------------------------------------------------------------------------------
  await step("w5. Watcher settings: digest cadence, hour and quiet hours are saved and survive a reload", async () => {
    const c = await newCtx();
    const pg = await c.newPage();
    try {
      await pg.goto(`${base}/#/supervisor`);
      await pg.reload();
      const watching = pg.getByRole("switch", { name: "Watch my sessions for me" });
      await visible(watching, "the watch switch");
      if ((await watching.getAttribute("aria-checked")) !== "true") await watching.click();
      await poll(async () => (await api("/supervisor/settings")).watch === true, "watching on");
      const digest = pg.getByLabel("Digest", { exact: true });
      await visible(digest, "the digest select");
      await digest.selectOption("daily");
      await poll(async () => (await api("/supervisor/settings")).digest === "daily", "daily saved");
      await visible(pg.getByLabel("Digest hour"), "the digest hour shows for a daily digest");
      await pg.getByLabel("Digest hour").selectOption("8");
      await poll(async () => (await api("/supervisor/settings")).digestHour === 8, "hour 8 saved");
      const quiet = pg.getByRole("switch", { name: "Quiet hours" });
      if ((await quiet.getAttribute("aria-checked")) !== "true") await quiet.click();
      await poll(async () => (await api("/supervisor/settings")).quietFrom !== (await api("/supervisor/settings")).quietTo, "quiet hours on");
      await pg.getByLabel("Quiet from").selectOption("23");
      await poll(async () => (await api("/supervisor/settings")).quietFrom === 23, "quiet from saved");
      await pg.getByLabel("Quiet until").selectOption("6");
      await poll(async () => {
        const s = await api("/supervisor/settings");
        return s.quietFrom === 23 && s.quietTo === 6;
      }, "quiet 23 to 6 saved");
      await a11y(pg, "w5 watcher settings");
      await pg.reload();
      eq(await pg.getByLabel("Digest", { exact: true }).inputValue(), "daily", "digest after reload");
      eq(await pg.getByLabel("Digest hour").inputValue(), "8", "hour after reload");
      eq(await pg.getByLabel("Quiet from").inputValue(), "23", "quiet from after reload");
      eq(await pg.getByLabel("Quiet until").inputValue(), "6", "quiet until after reload");
      // back to immediate, quiet hours off
      await pg.getByLabel("Digest", { exact: true }).selectOption("immediate");
      await pg.getByRole("switch", { name: "Quiet hours" }).click();
      await poll(async () => {
        const s = await api("/supervisor/settings");
        return s.digest === "immediate" && s.quietFrom === s.quietTo;
      }, "immediate and no quiet hours saved");
      await gone(pg.getByLabel("Quiet from"), "the quiet hour selects are gone");
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w6: approvals from a chat ----------------------------------------------------------------------------------------
  await step("w6. Project settings: 'Approvals from a chat' defaults to Safe, and None / All are saved and kept", async () => {
    const P = await post("/projects", { name: "W Remote" });
    const c = await newCtx();
    const pg = await c.newPage();
    const radio = (name) => pg.getByRole("radio", { name });
    try {
      await pg.goto(`${base}/#/p/${P.id}?tab=settings`);
      await pg.reload();
      await visible(pg.getByText("Approvals from a chat"), "the setting");
      eq(await radio(/Safe/).isChecked(), true, "Safe by default");
      await a11y(pg, "w6 project settings");
      for (const [label, value] of [["None", "none"], ["All", "all"], ["Safe", "safe"], ["None", "none"]]) {
        await radio(new RegExp(`^${label}`)).check();
        await pg.getByRole("button", { name: "Save", exact: true }).click();
        await poll(async () => ((await api(`/projects/${P.id}`)).remoteApprovals || "safe") === value, `saved as ${value}: ${JSON.stringify(await api(`/projects/${P.id}`))}`);
        await pg.reload();
        await poll(() => radio(new RegExp(`^${label}`)).isChecked(), `${label} kept after a reload`);
      }
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w7: the related-work check when creating work -------------------------------------------------------------------
  await step("w7. Creating work that someone already did: 'Related work found' offers Open it, Cancel and Create anyway", async () => {
    const P = await post("/projects", { name: "W Related" });
    const since = problems.length;
    const title = "Reconcile the invoices ledger";
    const t1 = await post(`/projects/${P.id}/tasks`, { title, spec: `${title}: match every invoice to a payment.` });
    await poll(async () => ["done", "blocked", "failed", "review"].includes((await api(`/projects/${P.id}/tasks?limit=50`)).find((x) => x.id === t1.id)?.state), "the first task ends", 60_000);
    const c = await newCtx();
    const pg = await c.newPage();
    const create = async () => {
      await pg.getByRole("button", { name: /New task/ }).click();
      const d = pg.getByRole("dialog");
      await d.getByLabel("Title").fill(title);
      await d.getByLabel("Spec").fill(`${title}: match every invoice to a payment.`);
      await d.getByRole("button", { name: "Create task" }).click();
    };
    const count = async () => (await api(`/projects/${P.id}/tasks?limit=50`)).length;
    try {
      await pg.goto(`${base}/#/p/${P.id}?tab=tasks`);
      await pg.reload();
      await create();
      const rel = pg.getByRole("dialog", { name: "Related work found" });
      await visible(rel, "the Related work found dialog");
      await visible(rel.getByRole("list", { name: "Related work" }).getByText(title), "the earlier task is listed");
      await visible(rel.getByRole("link", { name: "Open it" }), "Open it");
      await a11y(pg, "w7 related work dialog");
      await rel.getByRole("button", { name: "Cancel" }).click();
      await gone(pg.getByRole("dialog", { name: "Related work found" }), "the dialog closed");
      eq(await count(), 1, "Cancel created nothing");
      // the task form is still open: submit again and create anyway
      await pg.getByRole("dialog").getByRole("button", { name: "Create task" }).click();
      await visible(pg.getByRole("dialog", { name: "Related work found" }), "the dialog again");
      await pg.getByRole("dialog", { name: "Related work found" }).getByRole("button", { name: "Create anyway" }).click();
      await poll(async () => (await count()) === 2, "Create anyway created the second task");
      // Open it goes to the item
      await create().catch(() => {});
      const rel2 = pg.getByRole("dialog", { name: "Related work found" });
      await visible(rel2, "the dialog a third time");
      await rel2.getByRole("link", { name: "Open it" }).first().click();
      await gone(pg.getByRole("dialog", { name: "Related work found" }), "the dialog closed by Open it");
      eq(await count(), 2, "Open it created nothing");
      expectStatus(since, 409);
      await dropTasks(P.id);
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w8: the assistant on the work tools ------------------------------------------------------------------------------
  await step("w8. My assistant: work cards for what it finds, a clear task is started, a duplicate is held back, and acting on work asks first in the chat (per call, never 'always')", async () => {
    const P = await post("/projects", { name: "W Assistant" });
    await post("/threads", { title: "W assistant visible session", projectId: P.id });
    const c = await newCtx();
    const pg = await c.newPage();
    const composer = pg.getByRole("textbox", { name: "Message" });
    const send = async (t) => {
      await composer.fill(t);
      await pg.getByRole("button", { name: "Send", exact: true }).click();
    };
    const tasks = async () => (await api(`/projects/${P.id}/tasks?limit=50`)).filter((t) => t.title.includes("Reticulate") || t.title.includes("Slowjob"));
    try {
      await pg.goto(`${base}/#/supervisor`);
      await pg.reload();
      await visible(composer, "the assistant's composer");
      await send("assistant list work");
      const card = pg.locator('[data-kind="work-card"]').filter({ hasText: "W assistant visible session" });
      await visible(card, "a work card for the session");
      await visible(pg.getByText("Listed your work."), "the answer");
      await a11y(pg, "w8 assistant work cards");

      // a clear task is started after one confirmation in the chat (nothing exists before it)
      await send(`assistant start work pid=${P.id} title=Reticulate`);
      await visible(pg.getByRole("button", { name: "Confirm" }).last(), "Confirm to start the work");
      eq((await tasks()).length, 0, "nothing is created before the confirmation");
      await pg.getByRole("button", { name: "Confirm" }).last().click();
      await poll(async () => (await tasks()).length === 1, "the task is created", 60_000);
      await visible(pg.getByText("Started the work."), "the assistant says it started");
      await poll(async () => ["done", "blocked", "failed", "review"].includes((await tasks())[0].state), "that task ends", 60_000);

      // the same work again is held back: nothing is created, and the related work is reported
      await send(`assistant start work pid=${P.id} title=Reticulate`);
      await visible(pg.getByText("Related work exists, the work."), "the assistant reports related work");
      eq((await tasks()).length, 1, "a duplicate is not created");

      // acting on work asks first: a running task, cancel it
      const slow = await post(`/projects/${P.id}/tasks`, { title: "Slowjob", spec: "hang until released: the assistant test" });
      await poll(async () => (await tasks()).find((t) => t.id === slow.id)?.state === "running", "the slow task is running", 60_000);
      await send(`assistant cancel task ${slow.id}`);
      const ask = pg.getByText(/Confirm: Cancel task/).last().locator("xpath=ancestor::*[.//button[normalize-space()='Confirm']][1]");
      await visible(ask, "the confirmation in the chat");
      await visible(ask.getByRole("button", { name: "Confirm" }), "Confirm");
      eq(await ask.getByRole("button", { name: "Approve always" }).count(), 0, "no 'always' for acting on work");
      await a11y(pg, "w8 assistant confirmation");
      await ask.getByRole("button", { name: "Cancel" }).click();
      await visible(pg.getByText("I did not do it."), "the assistant stops after a no");
      const after = (await tasks()).find((t) => t.id === slow.id);
      eq(after.state, "running", `a denied cancel leaves the task running (${JSON.stringify(after)})`);
      await send(`assistant cancel task ${slow.id}`);
      await visible(pg.getByRole("button", { name: "Confirm" }), "asked again for the next call");
      await pg.getByRole("button", { name: "Confirm" }).click();
      await poll(async () => (await tasks()).find((t) => t.id === slow.id)?.state === "cancelled", "the task is cancelled after a yes", 30_000);
    } catch (e) {
      await dbg(pg, e);
      throw e;
      await dropTasks(P.id);
    } finally {
      fake.release();
      await c.close();
    }
  });

  // ---- w9: phone and accessibility of the new screens ---------------------------------------------------------------
  await step("w9. Phone: the assistant, Profile (tokens), Intake, project settings and the switcher fit the screen and pass axe", async () => {
    const P = await post("/projects", { name: "W Phone" });
    const c = await newCtx({ size: PHONE });
    const pg = await c.newPage();
    try {
      for (const [path, label, ready] of [
        ["/supervisor", "assistant", () => pg.getByRole("textbox", { name: "Message" })],
        ["/profile", "profile", () => pg.getByText("Access tokens · Connect an MCP client")],
        [`/p/${P.id}?tab=intake`, "intake", () => pg.getByText("No issue sources yet")],
        [`/p/${P.id}?tab=settings`, "project settings", () => pg.getByText("Approvals from a chat")],
      ]) {
        await pg.goto(`${base}/#${path}`);
        await pg.reload();
        await visible(ready(), `${label} rendered`);
        await noOverflow(pg, label);
        await a11y(pg, `w9 phone ${label}`);
      }
      // the switcher on a phone: the sidebar opens, the switcher lists the spaces
      await pg.goto(`${base}/#/`);
      await pg.reload();
      await pg.getByRole("button", { name: /menu|sidebar|navigation/i }).first().click().catch(() => {});
      const sw = pg.getByRole("button", { name: /Switch project/ }).first();
      await visible(sw, "the switcher button on a phone");
      await sw.click();
      const dlg = pg.getByRole("dialog", { name: "Switch project" });
      await visible(dlg, "the switcher on a phone");
      await noOverflow(pg, "switcher");
      await a11y(pg, "w9 phone switcher");
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w10: the keyboard palette ----------------------------------------------------------------------------------------
  await step("w10. Keyboard: Ctrl/Cmd+K opens the palette and jumps to My assistant, Ctrl/Cmd+P opens the project switcher", async () => {
    const P = await post("/projects", { name: "W Keys" });
    const c = await newCtx();
    const pg = await c.newPage();
    const mod = process.platform === "darwin" ? "Meta" : "Control";
    try {
      await pg.goto(`${base}/#/`);
      await pg.reload();
      await visible(pg.getByRole("main"), "the app");
      await pg.keyboard.press(`${mod}+k`);
      const pal = pg.getByRole("dialog").filter({ has: pg.getByPlaceholder(/Jump to a session, tab, project or command/) });
      await visible(pal, "the palette");
      await a11y(pg, "w10 palette");
      await pal.getByPlaceholder(/Jump to/).fill("assistant");
      await pg.keyboard.press("Enter");
      await pg.waitForURL(/#\/supervisor/);
      await visible(pg.getByRole("heading", { name: "My assistant" }), "My assistant");
      await pg.keyboard.press(`${mod}+p`);
      const sw = pg.getByRole("dialog", { name: "Switch project" });
      await visible(sw, "the switcher from the keyboard");
      await sw.getByPlaceholder("Switch project…").fill("W Keys");
      await pg.keyboard.press("Enter");
      await gone(pg.getByRole("dialog", { name: "Switch project" }), "the switcher closed");
      await pg.waitForURL(new RegExp(`#/p/${P.id}`));
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });

  // ---- w11: the changes list of a session ------------------------------------------------------------------------------
  await step("w11. Session Files tab: the Changes list shows what the agent wrote, Open the diff and Preview the file as it is now", async () => {
    // the earlier scenarios left sessions with live sandboxes (a person may hold five): make room for this one
    for (const t of (await api("/overview")).personal ?? []) if (t.kind !== "supervisor" && /^E2E /.test(t.title ?? "")) await drop(t.id);
    const th = await post("/threads", { title: "W changes" });
    const c = await newCtx();
    const pg = await c.newPage();
    try {
      await pg.goto(`${base}/#/t/${th.id}`);
      const composer = pg.getByRole("textbox", { name: "Message" });
      await visible(composer, "composer");
      await composer.fill("please write a file");
      await pg.getByRole("button", { name: "Send", exact: true }).click();
      await visible(pg.getByText("I wrote report.md"), "the reply");
      fake.release();
      await poll(async () => ["idle", "done"].includes((await api(`/threads/${th.id}`)).status), "the run ends", 90000);
      const tool = (await api(`/threads/${th.id}`)).messages.filter((m) => m.role === "tool").map((m) => JSON.stringify(m.content ?? m.parts ?? m).slice(0, 300));
      eq(tool.some((t) => /error|fail|denied/i.test(t)), false, `the write succeeded (${tool.join(" | ")})`);
      await pg.reload();
      await visible(pg.getByRole("tab", { name: "Files" }), "the Files tab");
      await pg.getByRole("tab", { name: "Files" }).click();
      const changes = pg.getByRole("region", { name: "Changes" });
      await visible(changes, "the Changes list");
      await visible(changes.getByRole("button", { name: "Open the diff of report.md" }), "the file's row");
      await a11y(pg, "w11 changes");
      await changes.getByRole("button", { name: "Preview report.md" }).click();
      await visible(pg.getByRole("dialog").getByText(/Report v1/), "the preview of the file");
      await pg.keyboard.press("Escape");
      await changes.getByRole("button", { name: "Open the diff of report.md" }).click();
      await visible(pg.getByRole("tab", { name: /^Diff/ }), "the Diff tab");
      await drop(th.id);
    } catch (e) {
      await dbg(pg, e);
      throw e;
    } finally {
      await c.close();
    }
  });
}
