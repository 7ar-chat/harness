// The assistant's work tools (the MCP server's tools, app/product/mcpserver/tools.go) answer in plain text for the
// model. These read that text back into work items, so the chat shows compact cards instead of the raw answer. The
// line format is mcpserver's `line()`:
//   - task t1 [needs_you: approval] Fix login · api · on it: alice (via mcp) · started 2h ago · PR #12 open · wants to run bash npm test · <url>

export const WORK_TOOLS = new Set(["list_work", "get_work", "check_work", "create_work", "act_on_work", "list_projects", "whats_waiting"]);

export const isWorkTool = (name: string) => WORK_TOOLS.has(name);

export interface WorkCard {
  kind: string;
  id: string;
  title: string;
  state: string;
  /** What it waits for (approval, answer, gate, merge, budget, repeated_failure, blocked). */
  need?: string;
  project?: string;
  owner?: string;
  via?: string;
  /** "started 2h ago", "done 3d ago". */
  when?: string;
  pr?: string;
  /** The need in words, or the summary. */
  detail?: string;
  /** The need must be answered in the web app. */
  webOnly?: boolean;
  url?: string;
}

const KINDS = "session|task|requirement|run";
const LINE = new RegExp(`^- (${KINDS}) (\\S+) \\[([a-z_]+)(?:: ([a-z_]+))?\\] (.*)$`);
const WHEN = /^(started|done|failed|cancelled) (just now|\d+[mhd] ago)$/;

const isURL = (s: string) => /^(https?:\/\/|\/)\S*$/.test(s);

/** One list line, or undefined when the line is not an item. */
export function parseWorkLine(line: string): WorkCard | undefined {
  const m = LINE.exec(line.trim());
  if (!m) return undefined;
  const [, kind, id, state, need, rest] = m as unknown as [string, string, string, string, string | undefined, string];
  const parts = rest.split(" · ");
  const card: WorkCard = { kind, id, state, title: parts.shift() ?? "" };
  if (need) card.need = need;
  let seenOwner = false;
  for (const p of parts) {
    if (p.startsWith("on it: ")) {
      seenOwner = true;
      const who = /^on it: (\S+)(?: \(via ([^)]+)\))?$/.exec(p);
      card.owner = who?.[1] === "-" ? undefined : who?.[1];
      if (who?.[2]) card.via = who[2];
    } else if (!seenOwner) card.project = p;
    else if (WHEN.test(p)) card.when = p;
    else if (/^PR #\d+ \w+$/.test(p)) card.pr = p;
    else if (isURL(p)) card.url = p;
    else {
      let d = p;
      if (d.endsWith("(web only)")) {
        card.webOnly = true;
        d = d.slice(0, -"(web only)".length).trim();
      }
      if (d) card.detail = d;
    }
  }
  return card;
}

/** Every item line of a list_work, whats_waiting or check_work answer. */
export function parseWorkList(text: string): WorkCard[] {
  return text.split("\n").flatMap((l) => {
    const c = parseWorkLine(l);
    return c ? [c] : [];
  });
}

const field = (text: string, name: string) => new RegExp(`^${name}: (.*)$`, "m").exec(text)?.[1]?.trim();

/** get_work's detail, or create_work's "Created …" answer. */
export function parseWorkDetail(text: string): WorkCard | undefined {
  const head = new RegExp(`^(?:Created )?(${KINDS}) (\\S+): (.*)$`, "m").exec(text);
  if (!head) return undefined;
  const [, kind, id, title] = head as unknown as [string, string, string, string];
  const card: WorkCard = { kind, id, title, state: "" };
  const state = field(text, "State");
  if (state) card.state = state.split(" ")[0]!;
  const project = field(text, "Project");
  if (project) card.project = project;
  const on = field(text, "On it");
  if (on) {
    const who = /^(\S+)(?: \(via ([^)]+)\))?$/.exec(on);
    if (who?.[1] && who[1] !== "-") card.owner = who[1];
    if (who?.[2]) card.via = who[2];
  }
  const when = field(text, "When");
  if (when) card.when = when.split(",")[0];
  const link = field(text, "Link");
  if (link && link !== "-") card.url = link;
  const pr = /^Pull request: (#\d+) \((\w+)\)/m.exec(text);
  if (pr) card.pr = `PR ${pr[1]} ${pr[2]}`;
  const need = field(text, "Waiting for");
  if (need) {
    card.need = need;
    card.state = card.state || "needs_you";
    const tool = /^ {2}Tool: (.*)$/m.exec(text)?.[1];
    const input = /^ {2}Input: (.*)$/m.exec(text)?.[1];
    const question = /^ {2}Question: (.*)$/m.exec(text)?.[1];
    const reason = /^ {2}Reason: (.*)$/m.exec(text)?.[1];
    card.detail = tool ? `wants to run ${tool}${input ? ` ${input}` : ""}` : question ? `asks: ${question}` : reason;
    card.webOnly = /^ {2}Must be answered in the web app/m.test(text);
  } else {
    const summary = field(text, "Summary");
    if (summary) card.detail = summary;
  }
  return card;
}

/** The cards of a work tool's answer: what it lists, shows, created or changed. */
export function workCards(tool: string, text: string): WorkCard[] {
  switch (tool) {
    case "get_work":
    case "create_work": {
      const d = parseWorkDetail(text);
      return d ? [d] : parseWorkList(text);
    }
    case "act_on_work": {
      const now = /^Now: (.*)$/m.exec(text)?.[1];
      const c = now ? parseWorkLine(`- ${now}`) : undefined;
      return c ? [c] : [];
    }
    default:
      return parseWorkList(text);
  }
}

/** The first line of a work tool's answer when it is a status line ("3 item(s), 1 waiting…", "Verdict: duplicate", "NOT DONE: …"). */
export function workHeadline(tool: string, text: string): string {
  const first = text.split("\n")[0]?.trim() ?? "";
  if (parseWorkLine(first)) return "";
  if ((tool === "get_work" || tool === "create_work") && parseWorkDetail(text)) return first.startsWith("Created ") ? "Created" : "";
  return first;
}

const label: Record<string, string> = {
  list_work: "Looked at work",
  get_work: "Read",
  check_work: "Checked for related work",
  create_work: "Started work",
  act_on_work: "Acted on work",
  list_projects: "Listed projects",
  whats_waiting: "What's waiting",
};

/** A short verb for the tool row. */
export const workToolLabel = (tool: string) => label[tool] ?? tool;

/** The sentence a person confirms for an assistant's work call (the web's approval card; Telegram and Slack get the
 * server's richer one). */
export function confirmSentence(tool: string, preview: string): string | undefined {
  if (tool !== "act_on_work" && tool !== "create_work") return undefined;
  let a: Record<string, unknown>;
  try {
    a = JSON.parse(preview) as Record<string, unknown>;
  } catch {
    return undefined;
  }
  const str = (k: string) => (typeof a[k] === "string" ? (a[k] as string) : "");
  if (tool === "create_work") return `Start “${str("title")}”, despite the related work found`;
  const what = `${str("kind")} ${str("id")}`;
  const text = str("text");
  const verbs: Record<string, string> = {
    approve: `Approve the pending request of ${what}`,
    deny: `Deny the pending request of ${what}`,
    retry: `Retry ${what}`,
    raise_budget: `Raise the budget of ${what}${typeof a.budget_usd === "number" ? ` to $${a.budget_usd}` : ""}${typeof a.budget_tokens === "number" ? ` (${a.budget_tokens} tokens)` : ""}`,
    gate_approve: `Pass the gate of ${what}`,
    gate_reject: `Send back the gate of ${what}`,
    merge: `Merge the pull request of ${what}`,
    cancel: `Cancel ${what}`,
    steer: `Send a message to ${what}`,
    answer: `Answer ${what}`,
  };
  const s = verbs[str("action")] ?? `${str("action")} on ${what}`;
  return text ? `${s}: “${text}”` : s;
}
