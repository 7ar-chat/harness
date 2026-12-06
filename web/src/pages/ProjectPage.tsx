import { Link, useNavigate } from "@tanstack/react-router";
import { IntakePanel } from "@/pages/Intake";
import { useProjectPlace } from "@/lib/place";
import { formatDistanceToNowStrict } from "date-fns";
import { ExternalLink, Plus, RefreshCw } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { AreaNav } from "@/components/app/shell/AreaNav";
import { ProjectAreaNav } from "@/components/app/shell/ProjectAreaNav";
import { locateTab } from "@/components/app/shell/areas";
import { isOwner, canWrite } from "@/api/client";
import {
  useAudit, useSeen, useDeleteProject, useGithub, useInvite, useInvites, useMe, useMembers, useOverview, useProject, useRecheckGithub, useRemoveMember, useRevokeInvite, useSetMember, useUpdateProject,
} from "@/api/queries";
import type { Role } from "@/api/types";
import { Empty, ErrorState, ListSkeleton, RoleBadge, StatusDot, UserAvatar } from "@/components/app/common";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Tabs, TabsContent } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { SectionIntro } from "@/components/app/SectionIntro";
import { isUnread } from "@/lib/unread";
import { Board } from "./Board";
import { MemoryManager } from "./Memory";
import { TasksTab } from "./Tasks";
import { CapabilitiesPanel, InsightsPanel, ProjectNotifications, RecipesPanel, Requirements, RolesPanel, SchedulesPanel, UsagePanel, WorkflowsPanel } from "@/lib/lazyPages";

const ago = (iso: string) => `${formatDistanceToNowStrict(new Date(iso))} ago`;

function RoleSelect({ value, onChange, disabled }: { value: Role; onChange: (r: Role) => void; disabled?: boolean }) {
  return (
    <Select value={value} onValueChange={(v) => onChange(v as Role)} disabled={disabled}>
      <SelectTrigger size="sm" className="w-28" aria-label="Role">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="owner">Owner</SelectItem>
        <SelectItem value="member">Member</SelectItem>
        <SelectItem value="viewer">Viewer</SelectItem>
      </SelectContent>
    </Select>
  );
}

function Members({ pid, owner, self }: { pid: string; owner: boolean; self: string }) {
  const members = useMembers(pid);
  const invites = useInvites(pid, owner);
  const setMember = useSetMember(pid);
  const remove = useRemoveMember(pid);
  const invite = useInvite(pid);
  const revoke = useRevokeInvite(pid);
  const navigate = useNavigate();
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<Role>("member");
  if (members.isLoading) return <ListSkeleton />;
  if (members.error) return <ErrorState error={members.error} retry={() => void members.refetch()} />;
  return (
    <div className="space-y-6">
      <ul className="divide-y rounded-lg border">
        {members.data?.map((m) => (
          <li key={m.login} className="flex items-center gap-3 p-3">
            <UserAvatar login={m.login} name={m.name} url={m.avatarUrl} className="size-8" />
            <div className="min-w-0 flex-1">
              <div className="truncate text-sm font-medium">{m.name || m.login}{m.login === self ? " (you)" : ""}</div>
              <div className="truncate text-xs text-muted-foreground">{m.email || m.login}</div>
            </div>
            {owner ? <RoleSelect value={m.role} onChange={(r) => setMember.mutate({ login: m.login, role: r })} /> : <RoleBadge role={m.role} />}
            {owner || m.login === self ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() => remove.mutate(m.login, { onSuccess: () => m.login === self && void navigate({ to: "/" }) })}
              >
                {m.login === self ? "Leave" : "Remove"}
              </Button>
            ) : null}
          </li>
        ))}
      </ul>
      {owner ? (
        <div className="space-y-3">
          <h2 className="text-sm font-medium">Invite by email</h2>
          <form
            className="flex flex-wrap gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              invite.mutate({ email: email.trim(), role }, { onSuccess: () => setEmail("") });
            }}
          >
            <Input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} placeholder="teammate@example.com" className="min-w-52 flex-1" aria-label="Email" />
            <RoleSelect value={role} onChange={setRole} />
            <Button type="submit" disabled={invite.isPending}>
              <Plus /> Invite
            </Button>
          </form>
          {invites.data?.length ? (
            <ul className="divide-y rounded-lg border">
              {invites.data.map((i) => (
                <li key={i.email} className="flex items-center gap-3 p-3 text-sm">
                  <span className="flex-1 truncate">{i.email}</span>
                  <Badge variant="outline">pending</Badge>
                  <RoleBadge role={i.role} />
                  <Button variant="ghost" size="sm" onClick={() => revoke.mutate(i.email)}>
                    Revoke
                  </Button>
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function Github({ pid, owner }: { pid: string; owner: boolean }) {
  const gh = useGithub(pid);
  const recheck = useRecheckGithub(pid);
  if (gh.isLoading || !gh.data) return gh.isLoading ? null : <p className="text-sm text-muted-foreground">GitHub integration is not available on this server.</p>;
  const g = recheck.data ?? gh.data;
  return (
    <div className="space-y-2 rounded-lg border p-4">
      <div className="flex items-center gap-2 text-sm font-medium">
        GitHub
        <Badge variant={g.connected ? "default" : "secondary"}>{g.connected ? "Connected" : g.configured ? "Not connected" : "Not configured"}</Badge>
      </div>
      {g.repo ? <div className="text-sm text-muted-foreground">{g.repo}</div> : null}
      {g.message ? <p className="text-sm text-muted-foreground">{g.message}</p> : null}
      {owner && g.configured && !g.connected ? (
        <div className="flex flex-wrap gap-2">
          {g.installUrl ? (
            <Button asChild>
              <a href={g.installUrl} target="_blank" rel="noreferrer">
                <ExternalLink /> Install GitHub App
              </a>
            </Button>
          ) : null}
          <Button variant="outline" onClick={() => recheck.mutate()} disabled={recheck.isPending}>
            <RefreshCw /> Check again
          </Button>
        </div>
      ) : null}
    </div>
  );
}

/** The levels of the remote-approval setting, each with its one-line explanation. */
const REMOTE_APPROVALS: { value: string; label: string; text: string }[] = [
  { value: "none", label: "None", text: "From a chat (the assistant, Telegram, Slack, MCP) people read, start work, steer, answer and cancel; every approval, gate, retry, budget and merge waits for the web." },
  { value: "safe", label: "Safe (default)", text: "Also approve or deny tool calls that stay inside the workspace (reads, edits, local commands) and touch no protected path, retry, and pass workflow gates; pushes, secrets, network, publishing, destructive commands and budgets stay in the web." },
  { value: "all", label: "All", text: "Everything from a chat, except \"always\" approvals and merges, which are web-only in every setting." },
];

function RemoteApprovalsField({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  return (
    <fieldset className="space-y-2">
      <legend className="text-sm font-medium">Approvals from a chat</legend>
      <p className="text-xs text-muted-foreground">What may be decided about this project's work from a chat, where the diff or the command may not be in view.</p>
      {REMOTE_APPROVALS.map((o) => (
        <label key={o.value} className="flex items-start gap-2 text-sm">
          <input type="radio" name="remote-approvals" value={o.value} checked={value === o.value} onChange={() => onChange(o.value)} className="mt-1" />
          <span>
            <span className="font-medium">{o.label}</span>
            <span className="block text-xs text-muted-foreground">{o.text}</span>
          </span>
        </label>
      ))}
    </fieldset>
  );
}

function Settings({ pid }: { pid: string }) {
  const { data: p } = useProject(pid);
  const update = useUpdateProject(pid);
  const del = useDeleteProject();
  const navigate = useNavigate();
  const [f, setF] = useState({ name: "", description: "", repoUrl: "", extraRepos: "", defaultBranch: "", slackChannel: "", remoteApprovals: "safe" });
  const [confirm, setConfirm] = useState(false);
  useEffect(() => {
    if (p) setF({ name: p.name, description: p.description ?? "", repoUrl: p.repoUrl ?? "", extraRepos: (p.extraRepos ?? []).join("\n"), defaultBranch: p.defaultBranch ?? "", slackChannel: p.slackChannel ?? "", remoteApprovals: p.remoteApprovals || "safe" });
  }, [p]);
  const set = (k: keyof typeof f) => (e: { target: { value: string } }) => setF({ ...f, [k]: e.target.value });
  return (
    <div className="space-y-8">
      <form
        className="max-w-xl space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          const { extraRepos, ...rest } = f;
          update.mutate({ ...rest, extraRepos: extraRepos.split(/\s+/).filter(Boolean) });
        }}
      >
        <h2 className="text-base font-semibold">General</h2>
        <div className="space-y-2">
          <Label htmlFor="s-name">Name</Label>
          <Input id="s-name" value={f.name} onChange={set("name")} required />
        </div>
        <div className="space-y-2">
          <Label htmlFor="s-desc">Description</Label>
          <Textarea id="s-desc" value={f.description} onChange={set("description")} rows={3} />
        </div>
        <RemoteApprovalsField value={f.remoteApprovals} onChange={(remoteApprovals) => setF({ ...f, remoteApprovals })} />
        <h2 className="border-t pt-4 text-base font-semibold">Repositories</h2>
        <div className="space-y-2">
          <Label htmlFor="s-repo">Repository URL</Label>
          <Input id="s-repo" value={f.repoUrl} onChange={set("repoUrl")} type="url" placeholder="https://github.com/org/repo" />
        </div>
        <div className="space-y-2">
          <Label htmlFor="s-more-repos">More repositories</Label>
          <Textarea id="s-more-repos" value={f.extraRepos} onChange={set("extraRepos")} rows={3} placeholder={"https://github.com/org/api\nhttps://github.com/org/web"} disabled={!f.repoUrl.trim()} />
          <p className="text-xs text-muted-foreground">
            One URL per line, up to 10. Every session clones them beside the main repository, each in its own folder under /workspace/repos, and can commit in
            each. GitHub repositories need the GitHub App installed on them too.
          </p>
        </div>
        <div className="space-y-2">
          <Label htmlFor="s-branch">Default branch</Label>
          <Input id="s-branch" value={f.defaultBranch} onChange={set("defaultBranch")} placeholder="main" />
        </div>
        <h2 className="border-t pt-4 text-base font-semibold">Slack</h2>
        <div className="space-y-2">
          <Label htmlFor="s-slack">Slack channel</Label>
          <Input id="s-slack" value={f.slackChannel} onChange={set("slackChannel")} placeholder="#proj-payments or a channel id" />
          <p className="text-xs text-muted-foreground">
            Questions (with their choices as buttons), failures and approvals of this project's sessions are announced there. Leave empty for direct
            messages only. Invite the app to a private channel first.
          </p>
        </div>
        <Button type="submit" disabled={update.isPending}>
          Save
        </Button>
      </form>
      <Github pid={pid} owner />
      <div className="max-w-xl rounded-lg border border-destructive/40 p-4">
        <h2 className="text-sm font-medium text-destructive">Danger zone</h2>
        <p className="my-2 text-sm text-muted-foreground">Deleting the project removes its members, memory links and session access.</p>
        <Button variant="destructive" onClick={() => setConfirm(true)}>
          Delete project
        </Button>
      </div>
      <AlertDialog open={confirm} onOpenChange={setConfirm}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete {p?.name}?</AlertDialogTitle>
            <AlertDialogDescription>This cannot be undone.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => del.mutate(pid, { onSuccess: () => void navigate({ to: "/" }) })}>Delete</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

const VERB: Record<string, string> = { create: "created", update: "updated", delete: "deleted", send: "sent", approve: "approved", deny: "denied", remove: "removed", invite: "invited", join: "joined", leave: "left", start: "started", cancel: "cancelled", run: "ran", set: "set", dispatch: "dispatched", import: "imported", publish: "published", resume: "resumed" };

/** "task.create" reads as "created a task"; anything not recognised is shown as it is. */
const SPECIAL: Record<string, string> = { "run.send": "sent a message", "thread.create": "started a session", "project.create": "created this project", "member.set": "changed a member role", "run.cancel": "stopped a run" };

export function describeAction(action: string): string {
  if (SPECIAL[action]) return SPECIAL[action]!;
  const m = /^([a-z_-]+)\.([a-z_-]+)$/.exec(action);
  const verb = m ? VERB[m[2]!] : undefined;
  if (!m || !verb) return action;
  const noun = m[1]!.replace(/[_-]/g, " ");
  return `${verb} ${/^[aeiou]/.test(noun) ? "an" : "a"} ${noun}`;
}

function Audit({ pid }: { pid: string }) {
  const a = useAudit(pid, 200);
  if (a.isLoading) return <ListSkeleton />;
  if (a.error) return <ErrorState error={a.error} retry={() => void a.refetch()} />;
  if (!a.data?.length) return <Empty title="No activity yet" />;
  return (
    <ul className="divide-y rounded-lg border">
      {a.data.map((e) => (
        <li key={e.id} className="flex items-center gap-3 p-3 text-sm">
          <UserAvatar login={e.actor} className="size-6" />
          <div className="min-w-0 flex-1">
            <span className="font-medium">{e.actor}</span>
            {e.onBehalfOf ? <span className="text-muted-foreground"> for {e.onBehalfOf}</span> : null} <span className="text-muted-foreground">{describeAction(e.action)}</span>
            {e.threadId ? (
              <Link to="/t/$threadId" params={{ threadId: e.threadId }} className="ml-2 text-xs underline">
                session
              </Link>
            ) : null}
          </div>
          <time className="shrink-0 text-xs text-muted-foreground" dateTime={e.at}>
            {ago(e.at)}
          </time>
        </li>
      ))}
    </ul>
  );
}

export function ProjectPage() {
  const { projectId, search } = useProjectPlace();
  const tab = search.tab;
  const project = useProject(projectId);
  const overview = useOverview().data;
  const seen = useSeen();
  const self = useMe().data?.user.login ?? "";
  if (project.isLoading) return <ListSkeleton />;
  if (project.error || !project.data) return <ErrorState error={project.error} retry={() => void project.refetch()} />;
  const p = project.data;
  const owner = isOwner(p.role);
  const threads = (overview?.projects.find((x) => x.id === projectId)?.threads ?? []).filter((t) => t.kind !== "supervisor").sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
  // The project's areas are the top row of tabs (at most six), the area's views a sub-navigation below it. Every old ?tab= id is a view
  // of one area, so ?tab=members opens Settings, Members. A task, requirement, workflow or run opened on its own has neither.
  const located = locateTab(tab);
  const detail = !!(search.task || search.req || search.wf || search.run);
  const frame = (body: ReactNode) => (located && !detail ? <AreaNav area={located.area} current={located.view.id} projectId={projectId} owner={owner}>{body}</AreaNav> : body);
  return (
    <ScrollArea className="h-full">
      <div className="space-y-4 p-4 md:p-6">
        {located && !detail ? <ProjectAreaNav projectId={projectId} owner={owner} current={located.area.id} currentView={located.view.id} /> : null}
        {frame(<>
        <SectionIntro section={tab ?? "board"} />
        <Tabs value={tab ?? "board"}>
          <TabsContent value="board" className="mt-0">
            <Board projectId={projectId} />
          </TabsContent>
          <TabsContent value="overview" className="mt-0 space-y-4">
            {p.description ? <p className="text-sm text-muted-foreground">{p.description}</p> : null}
            <div className="flex flex-wrap items-center gap-3 text-xs text-muted-foreground">
              {[p.repoUrl, ...(p.extraRepos ?? [])].filter(Boolean).map((u) => (
                <a key={u} href={u} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 hover:underline">
                  <ExternalLink className="size-3" /> {u}
                </a>
              ))}
            </div>
            <Github pid={projectId} owner={owner} />
            {threads.length ? (
              <ul className="divide-y rounded-lg border">
                {threads.map((t) => (
                  <li key={t.id}>
                    <Link to="/t/$threadId" params={{ threadId: t.id }} className="flex items-center gap-3 p-3 hover:bg-accent">
                      <StatusDot status={t.status} unread={isUnread(seen, t.id, t.updatedAt)} />
                      <span className="min-w-0 flex-1 truncate text-sm">{t.title || "(untitled)"}</span>
                      <span className="text-xs text-muted-foreground">{ago(t.updatedAt)}</span>
                    </Link>
                  </li>
                ))}
              </ul>
            ) : (
              <Empty title="No sessions yet">Start one to put an agent on this project.</Empty>
            )}
          </TabsContent>
          <TabsContent value="members" className="mt-0">
            <Members pid={projectId} owner={owner} self={self} />
          </TabsContent>
          <TabsContent value="memory" className="mt-0">
            <MemoryManager project={projectId} compact readOnly={!canWrite(p.role)} />
          </TabsContent>
          <TabsContent value="intake" className="mt-0">
            <IntakePanel projectId={projectId} />
          </TabsContent>
          <TabsContent value="requirements" className="mt-0">
            <Requirements projectId={projectId} role={p.role} />
          </TabsContent>
          <TabsContent value="capabilities" className="mt-0">
            <CapabilitiesPanel scope={{ kind: "project", projectId, canEdit: owner }} />
          </TabsContent>
          <TabsContent value="roles" className="mt-0">
            <RolesPanel projectId={projectId} canEdit={canWrite(p.role)} />
          </TabsContent>
          <TabsContent value="schedules" className="mt-0">
            <SchedulesPanel projectId={projectId} canEdit={canWrite(p.role)} owner={owner} />
          </TabsContent>
          <TabsContent value="recipes" className="mt-0">
            <RecipesPanel projectId={projectId} canEdit={canWrite(p.role)} owner={owner} />
          </TabsContent>
          <TabsContent value="notifications" className="mt-0">
            <ProjectNotifications projectId={projectId} canEdit={owner} />
          </TabsContent>
          <TabsContent value="usage" className="mt-0">
            <UsagePanel projectId={projectId} />
          </TabsContent>
          <TabsContent value="insights" className="mt-0">
            <InsightsPanel projectId={projectId} />
          </TabsContent>
          <TabsContent value="workflows" className="mt-0">
            <WorkflowsPanel projectId={projectId} role={p.role} />
          </TabsContent>
          <TabsContent value="audit" className="mt-0">
            <Audit pid={projectId} />
          </TabsContent>
          <TabsContent value="tasks" className="mt-0">
            <TasksTab projectId={projectId} role={p.role} />
          </TabsContent>
          {owner ? (
            <TabsContent value="settings" className="mt-0">
              <Settings pid={projectId} />
            </TabsContent>
          ) : null}
        </Tabs>
        </>)}
      </div>
    </ScrollArea>
  );
}
