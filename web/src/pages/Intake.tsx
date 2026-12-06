// Intake: the open issues of everything the project tracks work in (its repositories, and Linear and Jira when the
// owner connected them), with Investigate, which starts a session on an issue and opens it.
import { useNavigate } from "@tanstack/react-router";
import { formatDistanceToNowStrict } from "date-fns";
import { AlertTriangle, ExternalLink, Inbox, Link2, RefreshCw, Search, Settings2, Telescope } from "lucide-react";
import { useMemo, useState } from "react";
import {
  filterIssues,
  type IntakeIssue,
  type IntakeSource,
  type TrackerKind,
  useDisconnectTracker,
  useIntake,
  useIntakeTracker,
  useInvestigate,
  usePutTracker,
} from "@/api/intake";
import { useProject } from "@/api/queries";
import { Empty, ErrorState, ListSkeleton } from "@/components/app/common";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";
import { useRelatedWork } from "@/components/app/RelatedWork";

const ago = (iso?: string) => (iso ? `${formatDistanceToNowStrict(new Date(iso))} ago` : "");

const STATUS_LABEL: Record<string, string> = {
  backlog: "Backlog",
  ready: "Ready",
  in_progress: "In progress",
  in_review: "In review",
  done: "Done",
  rejected: "Rejected",
};

function LinearDialog({ projectId, onClose }: { projectId: string; onClose: () => void }) {
  const cur = useIntakeTracker(projectId, "linear").data;
  const put = usePutTracker(projectId, "linear");
  const off = useDisconnectTracker(projectId, "linear");
  const [apiKey, setApiKey] = useState("");
  const [team, setTeam] = useState(cur?.team ?? "");
  const connected = !!cur?.connected;
  const ready = apiKey.trim() !== "" || (connected && !!cur?.hasToken);
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{connected ? "Linear settings" : "Connect Linear"}</DialogTitle>
          <DialogDescription>Open issues are read from one Linear workspace. The API key is stored encrypted on the server and cannot be read back.</DialogDescription>
        </DialogHeader>
        <form
          className="space-y-3"
          onSubmit={(e) => {
            e.preventDefault();
            put.mutate({ apiKey: apiKey.trim(), team: team.trim() }, { onSuccess: onClose });
          }}
        >
          <div className="space-y-1">
            <Label htmlFor="linear-key">API key</Label>
            <Input id="linear-key" type="password" value={apiKey} onChange={(e) => setApiKey(e.target.value)} placeholder={connected ? "Leave empty to keep the saved one" : "lin_api_…"} autoComplete="new-password" />
            <p className="text-xs text-muted-foreground">A personal API key, from Linear's Settings, Security &amp; access.</p>
          </div>
          <div className="space-y-1">
            <Label htmlFor="linear-team">Team key (optional)</Label>
            <Input id="linear-team" value={team} onChange={(e) => setTeam(e.target.value)} placeholder="ENG" autoComplete="off" />
            <p className="text-xs text-muted-foreground">Only this team's issues. Empty lists every team the key can see.</p>
          </div>
          <DialogFooter className="gap-2 sm:justify-between">
            {connected ? (
              <Button type="button" variant="ghost" disabled={off.isPending} onClick={() => off.mutate(undefined, { onSuccess: onClose })}>Disconnect</Button>
            ) : (
              <span />
            )}
            <Button type="submit" disabled={!ready || put.isPending}>{connected ? "Save" : "Connect"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function JiraDialog({ projectId, onClose }: { projectId: string; onClose: () => void }) {
  const cur = useIntakeTracker(projectId, "jira").data;
  const put = usePutTracker(projectId, "jira");
  const off = useDisconnectTracker(projectId, "jira");
  const [baseUrl, setBaseUrl] = useState(cur?.baseUrl ?? "");
  const [email, setEmail] = useState(cur?.email ?? "");
  const [token, setToken] = useState("");
  const [project, setProject] = useState(cur?.project ?? "");
  const [jql, setJql] = useState(cur?.jql ?? "");
  const connected = !!cur?.connected;
  const ready = baseUrl.trim() !== "" && project.trim() !== "" && (token.trim() !== "" || (connected && !!cur?.hasToken));
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{connected ? "Jira settings" : "Connect Jira"}</DialogTitle>
          <DialogDescription>Open issues are read from one Jira project. The token is stored encrypted on the server and cannot be read back.</DialogDescription>
        </DialogHeader>
        <form
          className="space-y-3"
          onSubmit={(e) => {
            e.preventDefault();
            put.mutate({ baseUrl: baseUrl.trim(), email: email.trim(), token: token.trim(), project: project.trim(), jql: jql.trim() }, { onSuccess: onClose });
          }}
        >
          <div className="space-y-1">
            <Label htmlFor="jira-base">Site address</Label>
            <Input id="jira-base" value={baseUrl} onChange={(e) => setBaseUrl(e.target.value)} placeholder="https://your-site.atlassian.net" autoComplete="off" />
          </div>
          <div className="space-y-1">
            <Label htmlFor="jira-project">Project key</Label>
            <Input id="jira-project" value={project} onChange={(e) => setProject(e.target.value)} placeholder="PROJ" autoComplete="off" />
          </div>
          <div className="space-y-1">
            <Label htmlFor="jira-email">Account email (Jira Cloud)</Label>
            <Input id="jira-email" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="you@example.com" autoComplete="off" />
            <p className="text-xs text-muted-foreground">Leave empty for Jira Data Center, where the token is a personal access token.</p>
          </div>
          <div className="space-y-1">
            <Label htmlFor="jira-token">API token</Label>
            <Input id="jira-token" type="password" value={token} onChange={(e) => setToken(e.target.value)} placeholder={connected ? "Leave empty to keep the saved one" : ""} autoComplete="new-password" />
          </div>
          <div className="space-y-1">
            <Label htmlFor="jira-jql">JQL (optional)</Label>
            <Input id="jira-jql" value={jql} onChange={(e) => setJql(e.target.value)} placeholder="project = PROJ AND statusCategory != Done" autoComplete="off" />
            <p className="text-xs text-muted-foreground">Replaces the default query: the project's issues that are not done, newest first.</p>
          </div>
          <DialogFooter className="gap-2 sm:justify-between">
            {connected ? (
              <Button type="button" variant="ghost" disabled={off.isPending} onClick={() => off.mutate(undefined, { onSuccess: onClose })}>Disconnect</Button>
            ) : (
              <span />
            )}
            <Button type="submit" disabled={!ready || put.isPending}>{connected ? "Save" : "Connect"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** The owner's connect or settings button of one tracker (nothing when the server cannot keep credentials). */
function TrackerButton({ projectId, kind, onOpen }: { projectId: string; kind: TrackerKind; onOpen: () => void }) {
  const t = useIntakeTracker(projectId, kind).data;
  if (!t?.available) return null;
  const name = kind === "linear" ? "Linear" : "Jira";
  return t.connected ? (
    <Button variant="ghost" size="sm" aria-label={`${name} settings`} onClick={onOpen}>
      <Settings2 className="size-4" aria-hidden /> {name}
    </Button>
  ) : (
    <Button variant="outline" size="sm" onClick={onOpen}>Connect {name}</Button>
  );
}

function IssueRow({ issue, source, canInvestigate, pending, onInvestigate }: { issue: IntakeIssue; source?: IntakeSource; canInvestigate: boolean; pending: boolean; onInvestigate: () => void }) {
  const linked = !!issue.requirementId;
  return (
    <li className="flex items-start gap-3 px-4 py-3" data-testid="intake-issue">
      <div className="min-w-0 flex-1 space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono text-xs text-muted-foreground">{issue.ref}</span>
          {issue.url ? (
            <a href={issue.url} target="_blank" rel="noreferrer noopener" className="min-w-0 truncate font-medium hover:underline">
              {issue.title}
              <ExternalLink className="ml-1 inline size-3 text-muted-foreground" aria-hidden />
            </a>
          ) : (
            <span className="min-w-0 truncate font-medium">{issue.title}</span>
          )}
          {linked ? (
            <Badge variant="secondary" title="A requirement of this project tracks this issue">
              <Link2 aria-hidden /> Linked{issue.requirementStatus ? ` · ${STATUS_LABEL[issue.requirementStatus] ?? issue.requirementStatus}` : ""}
            </Badge>
          ) : null}
          {issue.labels.map((l) => (
            <Badge key={l} variant="outline">{l}</Badge>
          ))}
        </div>
        <div className="text-xs text-muted-foreground">
          {[source?.label ?? issue.repo, issue.author ? `by ${issue.author}` : "", ago(issue.createdAt), linked && issue.threadIds?.length ? `${issue.threadIds.length} session${issue.threadIds.length === 1 ? "" : "s"}` : ""]
            .filter(Boolean)
            .join(" · ")}
        </div>
      </div>
      {canInvestigate ? (
        <Button size="sm" variant={linked ? "outline" : "default"} disabled={pending} onClick={onInvestigate} aria-label={`Investigate ${issue.ref}`}>
          <Telescope className="size-4" aria-hidden /> Investigate
        </Button>
      ) : null}
    </li>
  );
}

/** The Intake list of a project: filter by source, search, and Investigate an issue (opens the new session). */
export function IntakePanel({ projectId }: { projectId: string }) {
  const navigate = useNavigate();
  const role = useProject(projectId).data?.role;
  const q = useIntake(projectId);
  const investigate = useInvestigate(projectId);
  const related = useRelatedWork(investigate.isPending);
  const [source, setSource] = useState("all");
  const [query, setQuery] = useState("");
  const [dialog, setDialog] = useState<TrackerKind | null>(null);
  const sources = useMemo(() => q.data?.sources ?? [], [q.data]);
  const byId = useMemo(() => new Map(sources.map((s) => [s.id, s])), [sources]);
  const shown = useMemo(() => filterIssues(q.data?.issues ?? [], source, query), [q.data, source, query]);
  const owner = role === "owner";
  const canInvestigate = role === "owner" || role === "member";
  const failing = sources.filter((s) => s.error && (source === "all" || s.id === source));

  // The work is a factory task when the server has the agent factory (it opens in the Tasks tab), else a session. Related
  // work found (409): the dialog lists it; "Create anyway" investigates with the check's token.
  const run = (i: IntakeIssue, acknowledged?: string) =>
    investigate.mutate(
      { ...i, acknowledged },
      {
        onSuccess: (r) =>
          void (r.taskId
            ? navigate({ to: "/p/$projectId", params: { projectId }, search: { tab: "tasks", task: r.taskId } })
            : r.sessionId && navigate({ to: "/t/$threadId", params: { threadId: r.sessionId } })),
        onError: (err) => void related.catch(err, (tok) => run(i, tok), [i.title, i.body].filter(Boolean).join("\n\n")),
      },
    );

  let body: React.ReactNode;
  if (q.isPending) body = <ListSkeleton />;
  else if (q.isError) body = <ErrorState error={q.error} retry={() => void q.refetch()} />;
  else if (sources.length === 0)
    body = (
      <Empty icon={<Inbox className="size-8" />} title="No issue sources yet">
        Link a GitHub, GitLab or Gitea repository to the project{owner ? ", or connect Linear or Jira above," : ""} to see its open issues here.
      </Empty>
    );
  else if (shown.length === 0)
    body = (
      <Empty icon={<Inbox className="size-8" />} title={query || source !== "all" ? "No matching issues" : "No open issues"}>
        {query || source !== "all" ? "Try another search or source." : "Every source is clear."}
      </Empty>
    );
  else
    body = (
      <ul className="divide-y rounded-md border" aria-label="Issues">
        {shown.map((i) => (
          <IssueRow
            key={`${i.source}:${i.ref}`}
            issue={i}
            source={byId.get(i.source)}
            canInvestigate={canInvestigate}
            pending={investigate.isPending && investigate.variables?.source === i.source && investigate.variables?.ref === i.ref}
            onInvestigate={() => run(i)}
          />
        ))}
      </ul>
    );

  return (
    <section className="space-y-3 p-4" aria-label="Intake">
      {related.dialog}
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-48 flex-1">
          <Search className="pointer-events-none absolute top-1/2 left-2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden />
          <Input className="pl-8" type="search" aria-label="Search issues" placeholder="Search issues" value={query} onChange={(e) => setQuery(e.target.value)} />
        </div>
        {owner ? (
          <>
            <TrackerButton projectId={projectId} kind="linear" onOpen={() => setDialog("linear")} />
            <TrackerButton projectId={projectId} kind="jira" onOpen={() => setDialog("jira")} />
          </>
        ) : null}
        <Button variant="ghost" size="icon" aria-label="Refresh" disabled={q.isFetching} onClick={() => void q.refetch()}>
          <RefreshCw className={cn("size-4", q.isFetching && "animate-spin")} aria-hidden />
        </Button>
      </div>
      {sources.length > 0 ? (
        <div role="group" aria-label="Source" className="flex flex-wrap gap-1">
          {[{ id: "all", label: "All", count: q.data?.issues.length ?? 0 }, ...sources].map((s) => (
            <Button key={s.id} size="sm" variant={source === s.id ? "secondary" : "ghost"} aria-pressed={source === s.id} onClick={() => setSource(s.id)}>
              {s.label}
              <span className="text-xs text-muted-foreground">{s.count}</span>
            </Button>
          ))}
        </div>
      ) : null}
      {failing.map((s) => (
        <p key={s.id} role="alert" className="flex items-center gap-2 rounded-md border border-destructive/40 px-3 py-2 text-sm">
          <AlertTriangle className="size-4 shrink-0 text-destructive" aria-hidden />
          <span>
            <span className="font-medium">{s.label}:</span> {s.error}
          </span>
        </p>
      ))}
      {body}
      {dialog === "linear" ? <LinearDialog projectId={projectId} onClose={() => setDialog(null)} /> : null}
      {dialog === "jira" ? <JiraDialog projectId={projectId} onClose={() => setDialog(null)} /> : null}
    </section>
  );
}
