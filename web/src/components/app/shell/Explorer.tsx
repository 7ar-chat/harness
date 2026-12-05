// The explorer: project switcher, a short primary list (Home, My assistant, Workflows, Usage, Settings), the projects and the sessions of the open space.
import { CircleHelp, Compass, Download, Ellipsis, FileText, ChevronDown, ChevronRight, ChevronsUpDown, ChartColumn, Folder, House, LogOut, Monitor, Moon, Plus, Settings, Sun, Trash2, UserCog, Users, Brain, WifiOff, Bot, Workflow } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useNavigate, useRouterState } from "@tanstack/react-router";
import { getDevUser, setDevUser } from "@/api/client";
import { useNeedsReview } from "@/api/factory";
import { useAdminUsers, useDeleteThread, useMe, useOverview, useSeen } from "@/api/queries";
import type { ThreadSummary } from "@/api/types";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { useFeed } from "@/lib/feed";
import { onboardingAuto, requestOnboarding } from "@/lib/onboarding";
import { GettingStarted } from "../onboarding/GettingStarted";
import { useTheme } from "@/lib/theme";
import { rememberUi } from "@/lib/serverPrefs";
import { isUnread } from "@/lib/unread";
import { cn } from "@/lib/utils";
import { StatusDot, UserAvatar } from "../common";
import { useDialogs } from "../dialogs";
import { NavLink, useShell } from "./context";
import { useProjectActions } from "./projectActions";
import { PROJECT_AREAS, areaHref, locateTab } from "./areas";


const byRecent = (a: ThreadSummary, b: ThreadSummary) => b.updatedAt.localeCompare(a.updatedAt);

const SECTION_KEY = "7ar.ui.section.";
const readSection = (title: string): boolean | undefined => {
  try {
    const v = localStorage.getItem(SECTION_KEY + title);
    return v === "1" ? true : v === "0" ? false : undefined;
  } catch {
    return undefined;
  }
};

/** A foldable group. A person's choice is remembered; `forceOpen` (the shown page is inside it) opens it without remembering. */
function Section({ title, label, count, action, badge, children, defaultOpen = true, forceOpen = false }: { title: string; label?: string; count?: number; action?: ReactNode; badge?: ReactNode; children: ReactNode; defaultOpen?: boolean; forceOpen?: boolean }) {
  const [open, setOpen] = useState(() => readSection(title) ?? defaultOpen);
  const shown = open || forceOpen;
  const toggle = () => {
    const next = !shown;
    setOpen(next);
    try {
      localStorage.setItem(SECTION_KEY + title, next ? "1" : "0");
    } catch {
      /* the choice just is not remembered */
    }
    rememberUi({ section: [title, next] });
  };
  return (
    <section aria-label={label ?? title} className="pb-1">
      <div className="group flex items-center pr-1">
        <button type="button" aria-expanded={shown} onClick={toggle} className="flex flex-1 items-center gap-1 rounded px-2.5 pb-1 pt-3 text-left text-[11px] font-medium uppercase tracking-[0.08em] text-muted-foreground hover:text-foreground focus-visible:outline-2">
          {shown ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
          {title}
          {count !== undefined ? <span> · {count}</span> : null}
          {!shown && badge ? <span className="ml-1.5 normal-case tracking-normal">{badge}</span> : null}
        </button>
        {action}
      </div>
      {shown ? <div className="flex flex-col gap-px">{children}</div> : null}
    </section>
  );
}

const rowCls = "group/row relative flex min-h-7 items-center gap-2 rounded-md px-2.5 py-1 text-[13px] text-sidebar-foreground outline-none hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring aria-[current=page]:bg-sidebar-accent aria-[current=page]:font-medium aria-[current=page]:text-sidebar-accent-foreground";

function Row({ href, k, icon, children, meta, onNavigate, label, title, current }: { href: string; k: string; icon?: ReactNode; children: ReactNode; meta?: ReactNode; onNavigate?: () => void; label?: string; title?: string; current?: boolean }) {
  const { tabs } = useShell();
  return (
    <NavLink href={href} onNavigate={onNavigate} aria-current={(current ?? tabs.active?.key === k) ? "page" : undefined} aria-label={label} title={title} className={rowCls}>
      {icon}
      <span className="min-w-0 flex-1 truncate">{children}</span>
      {meta}
    </NavLink>
  );
}


function SessionRow({ t, owner, onNavigate }: { t: ThreadSummary; owner?: boolean; onNavigate?: () => void }) {
  const seen = useSeen();
  const me = useMe().data?.user.login;
  const del = useDeleteThread();
  const navigate = useNavigate();
  const { tabs } = useShell();
  const [confirm, setConfirm] = useState(false);
  const canDelete = !!me && (t.createdBy === me || owner || !t.projectId);
  const unread = isUnread(seen, t.id, t.updatedAt, tabs.active?.id);
  return (
    <div className="group/s relative">
      <NavLink href={`/t/${t.id}`} onNavigate={onNavigate} aria-current={tabs.active?.key === `t:${t.id}` ? "page" : undefined} className={cn(rowCls, canDelete && "pr-8")}>
        <StatusDot status={t.status} unread={unread} />
        <span className={cn("min-w-0 flex-1 truncate", unread && "font-semibold")}>{t.title || "(untitled)"}</span>
      </NavLink>
      {canDelete ? (
        <button type="button" onClick={() => setConfirm(true)} aria-label={`Delete ${t.title || "session"}`} title="Delete session" className="absolute right-1 top-1/2 hidden size-6 -translate-y-1/2 items-center justify-center rounded text-muted-foreground hover:bg-sidebar-accent hover:text-foreground focus-visible:flex group-hover/s:flex group-focus-within/s:flex">
          <Trash2 className="size-3.5" />
        </button>
      ) : null}
      <AlertDialog open={confirm} onOpenChange={setConfirm}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete “{t.title || "(untitled)"}”?</AlertDialogTitle>
            <AlertDialogDescription>The session and its workspace are removed for everyone.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => del.mutate(t.id, { onSuccess: () => { tabs.close(`t:${t.id}`); if (tabs.active?.key === `t:${t.id}`) void navigate({ to: "/" }); } })}>Delete</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

export function UserMenu() {
  const me = useMe().data?.user;
  const { theme, setTheme } = useTheme();
  const [dev, setDev] = useState(getDevUser());
  const isAdmin = !!useMe().data?.admin;
  const { tabs } = useShell();
  const pendingUsers = useAdminUsers("pending", { enabled: isAdmin, refetchInterval: 30_000 }).data?.length ?? 0;
  const logout = async () => {
    try {
      await fetch("/auth/logout", { method: "POST", credentials: "same-origin" }).catch(() => undefined);
    } finally {
      location.assign("/");
    }
  };
  if (!me) return null;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button type="button" className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left outline-none hover:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-sidebar-ring data-[state=open]:bg-sidebar-accent">
          <span className="relative shrink-0">
            <span aria-hidden>
              <UserAvatar login={me.login} name={me.name} url={me.avatarUrl} className="size-6" />
            </span>
            {pendingUsers ? <span className="absolute -right-0.5 -top-0.5 size-2.5 rounded-full bg-warning ring-2 ring-sidebar" aria-label={`${pendingUsers} users awaiting approval`} /> : null}
          </span>
          <span className="min-w-0 flex-1 truncate text-[13px] text-sidebar-foreground">
            <span className="sr-only">User menu: </span>
            {me.name || me.login}
          </span>
          <ChevronsUpDown className="size-3.5 text-muted-foreground" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent side="top" align="start" className="w-64">
        <div className="flex items-center gap-2 px-2 py-1.5">
          <UserAvatar login={me.login} name={me.name} url={me.avatarUrl} className="size-8" />
          <div className="grid min-w-0 leading-tight">
            <span className="truncate text-sm font-medium">{me.name || me.login}</span>
            <span className="truncate text-xs text-muted-foreground">
              @{me.login}
              {isAdmin ? " · admin" : ""}
            </span>
          </div>
        </div>
        <DropdownMenuSeparator />
        <DropdownMenuItem onSelect={() => tabs.open("/profile")}>
          <UserCog /> Account
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => tabs.open("/memory")}>
          <Brain /> My memory
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem onSelect={() => requestOnboarding("welcome")}>
          <Compass /> Getting started
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => requestOnboarding("tour")}>
          <Compass /> Take the tour
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => tabs.open("/help")}>
          <CircleHelp /> Help
        </DropdownMenuItem>
        {isAdmin ? (
          <DropdownMenuItem onSelect={() => tabs.open("/admin")}>
            <Users /> Admin
            {pendingUsers ? <span className="ml-auto rounded-full bg-warning px-1.5 text-[10px] text-warning-foreground">{pendingUsers} pending</span> : null}
          </DropdownMenuItem>
        ) : null}
        <DropdownMenuSeparator />
        <DropdownMenuLabel>Theme</DropdownMenuLabel>
        {([["light", "Light", Sun], ["dark", "Dark", Moon], ["system", "System", Monitor]] as const).map(([v, label, Icon]) => (
          <DropdownMenuItem key={v} onSelect={() => setTheme(v)}>
            <Icon /> {label} {theme === v ? "✓" : ""}
          </DropdownMenuItem>
        ))}
        {import.meta.env.DEV ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuLabel>Dev user (X-Harness-User)</DropdownMenuLabel>
            <form
              className="flex gap-1 px-2 pb-1"
              onSubmit={(e) => {
                e.preventDefault();
                setDevUser(dev.trim());
                location.reload();
              }}
            >
              <Input value={dev} onChange={(e) => setDev(e.target.value)} placeholder="alice" className="h-8" aria-label="Dev user" onKeyDown={(e) => e.stopPropagation()} />
              <Button size="sm" type="submit">
                Switch
              </Button>
            </form>
          </>
        ) : null}
        <DropdownMenuSeparator />
        <DropdownMenuItem onSelect={() => void logout()} className="text-destructive focus:text-destructive">
          <LogOut /> Log out
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/** The project's actions (they used to be a header on every project page). */
function ProjectMenu() {
  const a = useProjectActions(useShell().projectId);
  const { openSwitcher } = useShell();
  const { project } = a ?? {};
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button type="button" aria-label="Project actions" className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground outline-none hover:bg-sidebar-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring data-[state=open]:bg-sidebar-accent">
          <Ellipsis className="size-4" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        {a && project ? (
          <>
            <DropdownMenuLabel className="truncate">
              {project.name} · {project.role}
            </DropdownMenuLabel>
            {a.canWrite ? (
              <DropdownMenuItem onSelect={a.newSession}>
                <Plus /> New session
              </DropdownMenuItem>
            ) : null}
            {a.canWrite ? (
              <DropdownMenuItem disabled={!a.canImport} title={a.importHint} onSelect={a.importAgents}>
                <FileText /> Import AGENTS.md
              </DropdownMenuItem>
            ) : null}
            {a.canWrite && !a.canImport ? <p className="px-2 pb-1 text-xs text-muted-foreground">{a.importHint}</p> : null}
            <DropdownMenuItem onSelect={a.exportMemory}>
              <Download /> Export MEMORY.md
            </DropdownMenuItem>
            <DropdownMenuSeparator />
          </>
        ) : null}
        <DropdownMenuItem onSelect={openSwitcher}>
          <ChevronsUpDown /> Switch project <span className="ml-auto text-xs text-muted-foreground">⌘P</span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

const badgeCls = "rounded-full bg-warning px-1.5 text-[10px] font-medium text-warning-foreground";
const iconBtnCls = "flex size-6 items-center justify-center rounded text-muted-foreground hover:bg-sidebar-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring data-[state=open]:bg-sidebar-accent";

/** The "+" of the recent sessions: in a project you can write to it asks where; otherwise it starts a personal session at once. */
function NewSessionButton({ project }: { project?: { id: string; name: string; role: string } }) {
  const { newSession } = useDialogs();
  if (!project || project.role === "viewer") {
    return (
      <button type="button" onClick={() => newSession()} aria-label="New personal session" title="New session" className={iconBtnCls}>
        <Plus className="size-3.5" />
      </button>
    );
  }
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button type="button" aria-label="New session" title="New session" className={iconBtnCls}>
          <Plus className="size-3.5" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        <DropdownMenuItem onSelect={() => newSession(project.id)}>
          <span className="truncate">New session in {project.name}</span>
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => newSession()}>New personal session</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

export const RECENT_SESSIONS = 8;

export function ExplorerBody({ onNavigate }: { onNavigate?: () => void }) {
  const overview = useOverview().data;
  const review = useNeedsReview().data;
  const { newProject } = useDialogs();
  const { projectId, openSwitcher, narrow, tabs } = useShell();
  // The Dashboard shows the full checklist: the folded line is for every other page, so it is never on screen twice.
  const onDashboard = useRouterState({ select: (r) => r.location.pathname === "/" });
  const { conn } = useFeed();
  const project = overview?.projects.find((p) => p.id === projectId);
  const total = review?.count ?? 0;
  // what waits for the person, per project (the badge beside each project)
  const waiting = new Map<string, number>();
  for (const x of [...(review?.threads ?? []), ...(review?.gates ?? []), ...(review?.tasks ?? [])]) if (x.projectId) waiting.set(x.projectId, (waiting.get(x.projectId) ?? 0) + 1);
  // sessions live in a space: the open project's own, or the personal ones in the personal space; every session is on the Sessions page
  const owners = new Map<string, boolean>((overview?.projects ?? []).flatMap((p) => p.threads.map((t) => [t.id, p.role === "owner"] as [string, boolean])));
  const pool = project ? project.threads : (overview?.personal ?? []);
  const recent = pool.filter((t) => t.kind !== "supervisor").sort(byRecent);
  const allHref = project ? `/p/${project.id}?tab=overview` : "/sessions";
  const activeKey = tabs.active?.key ?? "";
  const workflowsArea = PROJECT_AREAS.find((a) => a.id === "workflows")!;
  const inWorkflows = !!project && tabs.active?.projectId === project.id && locateTab(tabs.active.section ?? "board")?.area.id === "workflows";
  const settingsOn = activeKey === "page:/settings" || (activeKey === "page:me" && tabs.active?.href !== "/usage") || ["page:/jobs", "page:/profile", "page:/admin"].includes(activeKey);
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className={cn("flex shrink-0 items-center gap-2 px-2 pb-1 pt-2", narrow && "pr-12")}>
        <button type="button" onClick={openSwitcher} title="Switch project (Ctrl/Cmd+P)" className="flex min-w-0 flex-1 items-center gap-2 rounded-md px-2 py-1.5 text-left outline-none hover:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-sidebar-ring">
          <span aria-hidden className="flex size-[22px] shrink-0 items-center justify-center rounded-md bg-primary text-xs font-bold text-primary-foreground">
            7
          </span>
          <span className="min-w-0 flex-1 truncate font-semibold text-foreground">
            <span className="sr-only">Switch project: </span>
            {project?.name ?? (overview ? "Personal" : "7ar")}
          </span>
          {narrow ? null : (
            <span aria-hidden className="shrink-0 text-[11px] text-muted-foreground">
              switch ⌘P
            </span>
          )}
        </button>
        <ProjectMenu />
        {conn === "offline" ? <WifiOff className="size-4 shrink-0 text-destructive" aria-label="Offline, reconnecting" /> : null}
      </div>
      <nav aria-label="Explorer" className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden px-2 pb-2">
        {onboardingAuto() && !onDashboard ? <GettingStarted variant="explorer" projectId={projectId} onNavigate={onNavigate} /> : null}
        <div className="flex flex-col gap-px pt-1">
          <Row
            href="/"
            k="home"
            current={activeKey === "home" || activeKey === "page:/inbox"}
            icon={<House className="size-4 text-muted-foreground" />}
            onNavigate={onNavigate}
            title="Your dashboard and everything waiting for you"
            meta={total ? <span className={badgeCls} aria-label={`${total} waiting for you`}>{total}</span> : null}
          >
            Home
          </Row>
          <Row href="/supervisor" k="page:/supervisor" icon={<Bot className="size-4 text-muted-foreground" />} onNavigate={onNavigate} title="Your personal assistant: it watches your projects and can act for you">
            My assistant
          </Row>
          {project ? (
            <Row href={areaHref(workflowsArea, project.id, project.role === "owner", inWorkflows ? tabs.active?.section : undefined)} k="area:workflows" current={inWorkflows} icon={<Workflow className="size-4 text-muted-foreground" />} onNavigate={onNavigate} title={`Workflows of ${project.name}`}>
              Workflows
            </Row>
          ) : null}
          <Row href="/usage" k="usage" current={activeKey === "page:me" && tabs.active?.href === "/usage"} icon={<ChartColumn className="size-4 text-muted-foreground" />} onNavigate={onNavigate} title="What your agents cost, and your caps">
            Usage
          </Row>
          <Row href="/settings" k="settings" current={settingsOn} icon={<Settings className="size-4 text-muted-foreground" />} onNavigate={onNavigate} title="Your schedules, library, connectors, tools, memory and account">
            Settings
          </Row>
        </div>

        <Section
          title="Projects"
          count={overview?.projects.length || undefined}
          action={
            <button type="button" onClick={newProject} aria-label="New project" title="New project" className={iconBtnCls}>
              <Plus className="size-3.5" />
            </button>
          }
        >
          {!project && overview?.projects.length ? <p className="px-2.5 py-1 text-xs text-muted-foreground">Personal. Pick a project to see its work.</p> : null}
          {overview && !overview.projects.length ? (
            <p className="px-2.5 py-1 text-xs text-muted-foreground">
              No project yet.{" "}
              <button type="button" className="text-primary underline underline-offset-2" onClick={newProject}>
                Create one
              </button>
            </p>
          ) : null}
          {(overview?.projects ?? []).map((p) => {
            const n = waiting.get(p.id) ?? 0;
            return (
              <Row
                key={p.id}
                href={`/p/${p.id}`}
                k={`project:${p.id}`}
                current={tabs.active?.kind !== "session" && tabs.active?.projectId === p.id}
                icon={<Folder className="size-4 text-muted-foreground" />}
                onNavigate={onNavigate}
                label={n ? `${p.name}, ${n} waiting for you` : undefined}
                meta={n ? <span aria-hidden className={badgeCls}>{n}</span> : null}
              >
                {p.name}
              </Row>
            );
          })}
        </Section>

        <Section title={project ? `Sessions in ${project.name}` : "Personal sessions"} label={project ? `Sessions in ${project.name}` : "Personal sessions"} action={<NewSessionButton project={project} />}>
          {recent.length ? (
            recent.slice(0, RECENT_SESSIONS).map((t) => (
              <SessionRow key={t.id} t={t} owner={owners.get(t.id)} onNavigate={onNavigate} />
            ))
          ) : overview ? (
            <p className="px-2.5 py-1 text-xs text-muted-foreground">No sessions yet</p>
          ) : null}
          <Row href={allHref} k={project ? `project:${project.id}:sessions` : "page:/sessions"} onNavigate={onNavigate}>
            <span className="text-muted-foreground">{recent.length > RECENT_SESSIONS ? `View all ${recent.length} sessions` : "View all sessions"}</span>
          </Row>
        </Section>
      </nav>
      <div className="shrink-0 border-t border-sidebar-border px-2 py-1">
        <UserMenu />
      </div>
    </div>
  );
}
