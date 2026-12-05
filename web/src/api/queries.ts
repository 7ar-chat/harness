import { keepPreviousData, queryOptions, useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useLivePoll } from "@/lib/tabActive";
import { useCallback, useMemo } from "react";
import { toast } from "sonner";
import { api, ApiError, isUnsupported, putBytes } from "./client";
import { isNewerVisit, loadLocalSeen, saveLocalSeen } from "@/lib/unread";
import type { ThreadStatus, Requirement, RequirementDetail, RequirementImport, RequirementSettings } from "./generated";
import type {
  AdminUser, AuditEntry, AuthProvider, UserStatus, CapabilityAdd, CapabilityPut, CapabilityTestResult, CapabilityView, Connector, SkillConnTest, SkillConnView, GithubRepos, KnownUser, User, Command, GithubStatus, Invite, Me, Member, MemoryEntry, MemoryInput, MemoryList, MemoryStats, ModelList, Overview,
  PreviewInfo, Project, ProjectTemplate, ProjectWithRole, Role, Thread, WorkspaceFile,
} from "./types";

export const qk = {
  me: ["me"] as const,
  overview: ["overview"] as const,
  models: ["models"] as const,
  commands: ["commands"] as const,
  thread: (id: string) => ["thread", id] as const,
  supervisor: ["supervisor"] as const,
  project: (id: string) => ["project", id] as const,
  members: (id: string) => ["project", id, "members"] as const,
  invites: (id: string) => ["project", id, "invites"] as const,
  audit: (id: string) => ["project", id, "audit"] as const,
  github: (id: string) => ["project", id, "github"] as const,
  files: (thread: string, path: string) => ["files", thread, path] as const,
  seen: ["seen"] as const,
  adminUsers: (status?: string) => ["admin", "users", status ?? "all"] as const,
  providers: ["auth", "providers"] as const,
  capabilities: (pid?: string) => ["capabilities", pid ?? "user"] as const,
  skillConnections: (pid?: string) => ["skill-connections", pid ?? "user"] as const,
};

export const meQuery = queryOptions({ queryKey: qk.me, queryFn: () => api.get<Me>("/me"), staleTime: 60_000, retry: (n, e) => !(e instanceof ApiError && e.status < 500) && n < 2 });
export const overviewQuery = queryOptions({ queryKey: qk.overview, queryFn: () => api.get<Overview>("/overview"), staleTime: 30_000 });
export const modelsQuery = queryOptions({ queryKey: qk.models, queryFn: () => api.get<ModelList>("/models"), staleTime: 300_000, retry: 1 });
export const threadQuery = (id: string) => queryOptions({ queryKey: qk.thread(id), queryFn: () => api.get<Thread>(`/threads/${id}`), retry: (n, e) => !(e instanceof ApiError && e.status < 500) && n < 2 });
export const supervisorQuery = queryOptions({
  queryKey: qk.supervisor,
  queryFn: async () => {
    try {
      return await api.get<Thread>("/supervisor");
    } catch (e) {
      if (isUnsupported(e)) return null;
      throw e;
    }
  },
  retry: false,
  staleTime: 60_000,
});

/** Last visit per thread. `server` is false when the server has no /api/seen: the map then lives in local storage. */
export interface SeenState {
  server: boolean;
  seen: Record<string, string>;
}
export const seenQuery = queryOptions({
  queryKey: qk.seen,
  queryFn: async (): Promise<SeenState> => {
    try {
      return { server: true, seen: await api.get<Record<string, string>>("/seen") };
    } catch (e) {
      if (isUnsupported(e)) return { server: false, seen: loadLocalSeen() };
      throw e;
    }
  },
  retry: false,
  staleTime: 60_000,
});
const NO_SEEN: Record<string, string> = {};
/** The caller's last visit per thread; empty until loaded. */
export const useSeen = () => useQuery(seenQuery).data?.seen ?? NO_SEEN;

/**
 * Records a visit to a thread: the cached map updates at once (never backwards), then the server learns
 * about it. A failed save (e.g. a thread we cannot see) is undone by refetching the server's answer.
 */
export function useMarkSeen() {
  const qc = useQueryClient();
  const { mutate } = useMutation({
    mutationFn: (v: { threadId: string; at: string }) => api.post("/seen", v),
    onError: () => void qc.invalidateQueries({ queryKey: qk.seen }),
  });
  return useCallback(
    async (threadId: string, at: string = new Date().toISOString()) => {
      let s: SeenState;
      try {
        s = await qc.ensureQueryData(seenQuery);
      } catch {
        return; // the map could not be loaded; the next visit tries again
      }
      if (!isNewerVisit(s.seen, threadId, at)) return;
      const seen = { ...s.seen, [threadId]: at };
      void qc.cancelQueries({ queryKey: qk.seen }); // a refetch that started before this visit must not overwrite it
      qc.setQueryData<SeenState>(qk.seen, { ...s, seen });
      if (s.server) mutate({ threadId, at });
      else saveLocalSeen(seen);
    },
    [qc, mutate],
  );
}

export const useMe = () => useQuery(meQuery);
export const useOverview = () => useQuery(overviewQuery);

export interface BoardCard {
  threadId: string;
  title: string;
  createdBy?: string;
  status: ThreadStatus;
  updatedAt: string;
  why?: string;
  taskId?: string;
  taskState?: string;
  prNumber?: number;
  prUrl?: string;
  requirementId?: string;
  requirementTitle?: string;
}
export interface BoardColumn {
  id: "ready" | "running" | "needs_you" | "review" | "done";
  title: string;
  cards: BoardCard[];
}
/** The project's sessions as kanban columns. It refetches whenever the live feed refreshed the overview (a session changed) and every 30 s. */
export function useBoard(projectId: string) {
  const stamp = useQuery(overviewQuery).dataUpdatedAt;
  return useQuery({
    queryKey: ["board", projectId, stamp],
    queryFn: () => api.get<{ columns: BoardColumn[] }>(`/projects/${projectId}/board`),
    enabled: !!projectId,
    placeholderData: keepPreviousData,
    refetchInterval: 30_000,
  });
}
export const useModels = () => useQuery(modelsQuery);
export const useCommands = () =>
  useQuery({
    queryKey: qk.commands,
    queryFn: async () => {
      try {
        return await api.get<Command[]>("/commands");
      } catch (e) {
        if (isUnsupported(e)) return [];
        throw e;
      }
    },
    staleTime: 300_000,
    retry: false,
  });
export const useProject = (id: string) => useQuery({ queryKey: qk.project(id), queryFn: () => api.get<ProjectWithRole>(`/projects/${id}`), retry: false });
export const useMembers = (id: string) => useQuery({ queryKey: qk.members(id), queryFn: () => api.get<Member[]>(`/projects/${id}/members`), enabled: !!id });
export const useInvites = (id: string, enabled: boolean) => useQuery({ queryKey: qk.invites(id), queryFn: () => api.get<Invite[]>(`/projects/${id}/invites`), enabled });
export const useAudit = (id: string, limit = 100) => useQuery({ queryKey: qk.audit(id), queryFn: () => api.get<AuditEntry[]>(`/projects/${id}/audit?limit=${limit}`), enabled: !!id });
export const useGithub = (id: string) =>
  useQuery({
    queryKey: qk.github(id),
    queryFn: async () => {
      try {
        return await api.get<GithubStatus>(`/projects/${id}/github`);
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    retry: false,
  });
export const useFiles = (thread: string, path: string, enabled = true) =>
  useQuery({ queryKey: qk.files(thread, path), queryFn: () => api.get<WorkspaceFile[]>(`/threads/${thread}/files?path=${encodeURIComponent(path)}`), enabled, retry: false });

export interface MemScope {
  project?: string;
  /** The user's private layer inside the project. */
  mine?: boolean;
}
const memQuery = (sc: MemScope) => (sc.project ? `?project=${encodeURIComponent(sc.project)}${sc.mine ? "&mine=1" : ""}` : "");
const memPath = (sc: MemScope, suffix = "") => `/memory${suffix}${memQuery(sc)}`;
const memKey = (sc: MemScope, extra?: string) => ["memory", sc.project ?? "user", sc.mine ? "mine" : "shared", ...(extra ? [extra] : [])] as const;
export const useMemory = (sc: MemScope) => useQuery({ queryKey: memKey(sc), queryFn: () => api.get<MemoryList>(memPath(sc)) });
export const useMemoryStats = (sc: MemScope, enabled = true) =>
  useQuery({
    queryKey: memKey(sc, "stats"),
    queryFn: async () => {
      try {
        return await api.get<MemoryStats>(memPath(sc, "/stats"));
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    enabled,
    retry: false,
    staleTime: 30_000,
  });

export function errMessage(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
export const toastError = (e: unknown) => {
  if (e instanceof ApiError && e.status === 401) return;
  toast.error(errMessage(e));
};

/** Mutation helper: toasts failures, invalidates the given keys on success. */
function useAction<V, R>(fn: (v: V) => Promise<R>, invalidate: (v: V, r: R) => readonly (readonly unknown[])[], success?: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: fn,
    onSuccess: (r, v) => {
      for (const k of invalidate(v, r)) void qc.invalidateQueries({ queryKey: k });
      if (success) toast.success(success);
    },
    onError: toastError,
  });
}

/** The starting points offered when creating a project without a repository. */
export const useTemplates = () => useQuery({ queryKey: ["templates"], queryFn: () => api.get<ProjectTemplate[]>("/templates"), staleTime: Infinity });
/** Where the thread's app is previewed and whether it answers; polled while the Preview tab is open. */
export const usePreview = (threadId: string, enabled: boolean) =>
  useQuery({ queryKey: ["preview", threadId], queryFn: () => api.get<PreviewInfo>(`/threads/${threadId}/preview`), enabled, refetchInterval: useLivePoll(4000), retry: false });
export const useCreateProject = () =>
  useAction((b: { name: string; description?: string; repoUrl?: string; defaultBranch?: string; template?: string }) => api.post<Project>("/projects", b), () => [qk.me, qk.overview], "Project created");
export const useUpdateProject = (id: string) =>
  useAction((b: Partial<Pick<Project, "name" | "description" | "repoUrl" | "defaultBranch" | "slackChannel" | "extraRepos">>) => api.patch<ProjectWithRole>(`/projects/${id}`, b), () => [qk.project(id), qk.me, qk.overview], "Saved");
export const useDeleteProject = () => useAction((id: string) => api.del(`/projects/${id}`), () => [qk.me, qk.overview], "Project deleted");
export const useSetMember = (pid: string) => useAction((v: { login: string; role: Role }) => api.put(`/projects/${pid}/members/${encodeURIComponent(v.login)}`, { role: v.role }), () => [qk.members(pid)]);
export const useRemoveMember = (pid: string) => useAction((login: string) => api.del(`/projects/${pid}/members/${encodeURIComponent(login)}`), () => [qk.members(pid), qk.me, qk.overview]);
export const useInvite = (pid: string) =>
  useAction((v: { email: string; role: Role }) => api.post<{ added?: boolean } | Invite>(`/projects/${pid}/invites`, v), () => [qk.members(pid), qk.invites(pid)]);
export const useRevokeInvite = (pid: string) => useAction((email: string) => api.del(`/projects/${pid}/invites?email=${encodeURIComponent(email)}`), () => [qk.invites(pid)]);
export const useRecheckGithub = (pid: string) => useAction(() => api.post<GithubStatus>(`/projects/${pid}/github/connect`), () => [qk.github(pid), qk.project(pid)]);

export const useCreateThread = () => useAction((b: { title: string; projectId?: string; environment?: string }) => api.post<Thread>("/threads", b), () => [qk.overview]);
export const useRenameThread = (id: string) => useAction((title: string) => api.patch<Thread>(`/threads/${id}`, { title }), () => [qk.thread(id), qk.overview]);
export const useDeleteThread = () => useAction((id: string) => api.del(`/threads/${id}`), () => [qk.overview], "Session deleted");

const memInvalidate = () => [["memory"]] as const;
export const useSaveMemory = (sc: MemScope) =>
  useAction((v: { id?: string; input: Partial<MemoryInput> & { pinned?: boolean } }) => (v.id ? api.patch<MemoryEntry>(memPath(sc, `/${v.id}`), v.input) : api.post<MemoryEntry>(memPath(sc), v.input)), memInvalidate);
export const useDeleteMemory = (sc: MemScope) => useAction((id: string) => api.del(memPath(sc, `/${id}`)), memInvalidate);
export const useDecideMemory = (sc: MemScope) =>
  useAction((v: { id: string; action: "confirm" | "reject" }) => api.post(memPath(sc, `/${v.id}/${v.action}`)), memInvalidate);
/** Keeps or discards several entries; reports how many succeeded. */
export const useBulkDecide = (sc: MemScope) =>
  useAction(
    async (v: { ids: string[]; action: "confirm" | "reject" }) => {
      const rs = await Promise.allSettled(v.ids.map((id) => api.post(memPath(sc, `/${id}/${v.action}`))));
      return rs.filter((r) => r.status === "fulfilled").length;
    },
    memInvalidate,
  );
export const useImportAgents = (pid: string) => useAction(() => api.post<MemoryEntry>(`/projects/${pid}/memory/import-agents`), memInvalidate);

export const useSupervisorSettings = () =>
  useQuery({
    queryKey: ["supervisor", "settings"],
    queryFn: async () => {
      try {
        return await api.get<import("./types").SupervisorSettings>("/supervisor/settings");
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    retry: false,
  });
export const useSaveSupervisorSettings = () =>
  useAction((v: import("./types").SupervisorSettings) => api.put<import("./types").SupervisorSettings>("/supervisor/settings", v), () => [["supervisor", "settings"]]);

// ---- profile and connectors ----
export const useConnectors = (refetchInterval?: number) =>
  useQuery({
    queryKey: ["connectors"],
    queryFn: async () => {
      try {
        return await api.get<Connector[]>("/connectors");
      } catch (e) {
        if (isUnsupported(e)) return [];
        throw e;
      }
    },
    refetchInterval,
    retry: false,
  });

/** After a profile change, user objects appear in me, messages and members: refresh them all. */
const profileKeys = () => [qk.me, ["thread"], ["project"], qk.overview] as const;
export const useSaveProfile = () => useAction((displayName: string) => api.patch<User>("/me/profile", { displayName }), profileKeys, "Profile saved");
export const useUploadAvatar = () => useAction((blob: Blob) => putBytes<User>("/me/avatar", blob), profileKeys, "Avatar updated");
export const useRemoveAvatar = () => useAction(() => api.del<User>("/me/avatar"), profileKeys, "Avatar removed");
// ---- the user's document library ----
export interface UserDocument {
  name: string;
  size: number;
  mimeType: string;
  modified: string;
}
export const useDocuments = () =>
  useQuery({ queryKey: ["documents"], queryFn: () => api.get<UserDocument[]>("/me/documents"), retry: false });
export const useUploadDocument = () =>
  useAction((f: File) => putBytes<UserDocument>(`/me/documents/${encodeURIComponent(f.name)}`, f), () => [["documents"]], "Document saved");
export const useDeleteDocument = () => useAction((name: string) => api.del(`/me/documents/${encodeURIComponent(name)}`), () => [["documents"]], "Document deleted");
// ---- the job search ----
export interface JobCompany {
  name: string;
  ats: "greenhouse" | "lever" | "ashby";
  slug: string;
}
export interface JobProfile {
  enabled: boolean;
  mode: "queue" | "auto";
  titles: string[];
  exclude?: string[];
  locations?: string[];
  remoteOnly?: boolean;
  minSalary?: number;
  currency?: string;
  workAuth?: string[];
  needsSponsorship?: boolean;
  companies?: JobCompany[];
  blacklist?: string[];
  dealbreakers?: string;
  notes?: string;
  minScore: number;
  queueScore: number;
  dailyCap: number;
}
export interface Job {
  id: string;
  company: string;
  title: string;
  location?: string;
  remote?: boolean;
  url: string;
  status: string;
  score?: number;
  reason?: string;
  note?: string;
  seen: string;
  appliedAt?: string;
}
/** Something the job agent asked the person (no answer yet), or an answer it learned and keeps for later forms. */
export interface JobQuestion {
  id: string;
  text: string;
  answer?: string;
  jobId?: string;
  asked: string;
  answered?: string;
}
export interface JobsOverview {
  profile: JobProfile;
  counts: Record<string, number>;
  jobs: Job[];
  questions: JobQuestion[];
}
const jobsKey = ["jobs"] as const;
export const useJobs = () => useQuery({ queryKey: jobsKey, queryFn: () => api.get<JobsOverview>("/me/jobs"), retry: false, refetchInterval: useLivePoll(30000) });
/** Whether this server has the job-search use case at all (the answer the page itself gives: no 404 or 501). Asked once, not polled. */
export const useJobsAvailable = () =>
  useQuery({ queryKey: ["jobs", "available"], queryFn: async () => { await api.get<JobsOverview>("/me/jobs"); return true; }, retry: false, staleTime: 5 * 60_000 }).data === true;
export const useSaveJobProfile =() => useAction((p: JobProfile) => api.put<JobProfile>("/me/jobs/profile", p), () => [jobsKey], "Saved");
export const useAddJobBoard = () => useAction((url: string) => api.post<{ openJobs: number }>("/me/jobs/boards", { url }), () => [jobsKey], "Board added");
export const useScanJobs = () => useAction(() => api.post<{ added: number; boards: number; errors?: string[] }>("/me/jobs/scan"), () => [jobsKey]);
export const useOpenJobThread = () => useAction(() => api.post<{ threadId: string; started: boolean }>("/me/jobs/thread"), () => [jobsKey]);
export const useAnswerJobQuestion = () => useAction((v: { id: string; answer: string }) => api.post<JobQuestion>(`/me/jobs/questions/${v.id}`, { answer: v.answer }), () => [jobsKey], "Saved");
export const useForgetJobQuestion = () => useAction((id: string) => api.del(`/me/jobs/questions/${id}`), () => [jobsKey]);
export const useSetJobStatus = () => useAction((v: { id: string; status: string }) => api.patch<Job>(`/me/jobs/${v.id}`, { status: v.status }), () => [jobsKey]);
export const useDisconnect = (kind: "github" | "telegram" | "slack") => useAction(() => api.del(`/connectors/${kind}`), () => [["connectors"]], "Disconnected");
export const useTelegramLink = () => useAction(() => api.post<{ code: string; url: string; expiresAt: string }>("/connectors/telegram/link"), () => [["connectors"]]);
export const useSlackLink = () => useAction(() => api.post<{ code: string; expiresAt: string }>("/connectors/slack/link"), () => [["connectors"]]);
export const useSlackTest = () => useAction(() => api.post("/connectors/slack/test"), () => [], "Test message sent");
export const useTelegramTest = () => useAction(() => api.post("/connectors/telegram/test"), () => [], "Test message sent");
export const useGithubRepos = (q: string, enabled: boolean) =>
  useQuery({ queryKey: ["github-repos", q], queryFn: () => api.get<GithubRepos>(`/connectors/github/repos?q=${encodeURIComponent(q)}`), enabled, retry: false, staleTime: 15_000 });
export const useImportProject = () => useAction((repo: string) => api.post<Project>("/projects/import", { repo }), () => [qk.me, qk.overview, ["github-repos"]], "Project imported");

/** Every user we know of (me and the members of my projects) by login: name and avatar. */
export function useUserDirectory(): Map<string, KnownUser> {
  const me = useMe().data;
  const projects = me?.projects ?? [];
  const members = useQueries({
    queries: projects.map((p) => ({ queryKey: qk.members(p.id), queryFn: () => api.get<Member[]>(`/projects/${p.id}/members`), staleTime: 120_000 })),
    combine: (rs) => rs.flatMap((r) => r.data ?? []),
  });
  return useMemo(() => {
    const m = new Map<string, KnownUser>();
    for (const x of members) m.set(x.login, { login: x.login, name: x.name, avatarUrl: x.avatarUrl, email: x.email });
    if (me) m.set(me.user.login, me.user);
    return m;
  }, [members, me]);
}

// ---- capabilities (the MCP marketplace) ----
/** Where capabilities live: a project (pid) or the caller's own personal sessions (no pid). */
const capPath = (pid?: string, name?: string, suffix = "") => `${pid ? `/projects/${pid}` : "/me"}/capabilities${name ? `/${encodeURIComponent(name)}` : ""}${suffix}`;
/** The scope's capabilities, or null when this server has no marketplace (404/501). */
export const useCapabilities = (pid?: string, enabled = true) =>
  useQuery({
    queryKey: qk.capabilities(pid),
    queryFn: async () => {
      try {
        return await api.get<CapabilityView[]>(capPath(pid));
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    enabled,
    retry: false,
  });
export const useProjectCapabilities = (pid: string) => useCapabilities(pid, !!pid);
export const useMyCapabilities = () => useCapabilities();
export const usePutCapability = (pid?: string) =>
  useAction((v: { name: string; body: CapabilityPut }) => api.put<CapabilityView>(capPath(pid, v.name), v.body), () => [qk.capabilities(pid)]);
export const useAddCapability = (pid?: string) => useAction((b: CapabilityAdd) => api.post<CapabilityView>(capPath(pid), b), () => [qk.capabilities(pid)], "Server added");
export const useDeleteCapability = (pid?: string) => useAction((name: string) => api.del(capPath(pid, name)), () => [qk.capabilities(pid)]);
// ---- skill connections (skills that need an account: a Dokploy server...) ----
const skillPath = (pid?: string, name?: string, suffix = "") => `${pid ? `/projects/${pid}` : "/me"}/skill-connections${name ? `/${encodeURIComponent(name)}` : ""}${suffix}`;
/** The scope's connectable skills, or null when this server has none (404/501). */
export const useSkillConnections = (pid?: string) =>
  useQuery({
    queryKey: qk.skillConnections(pid),
    queryFn: async () => {
      try {
        return await api.get<SkillConnView[]>(skillPath(pid));
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    retry: false,
  });
export const usePutSkillConnection = (pid?: string) =>
  useAction((v: { name: string; body: { enabled?: boolean; fields?: Record<string, string> } }) => api.put<SkillConnView>(skillPath(pid, v.name), v.body), () => [qk.skillConnections(pid)]);
export const useDeleteSkillConnection = (pid?: string) => useAction((name: string) => api.del(skillPath(pid, name)), () => [qk.skillConnections(pid)], "Disconnected");
export const useTestSkillConnection = (pid?: string) => useAction((name: string) => api.post<SkillConnTest>(skillPath(pid, name, "/test")), () => []);

export const useTestCapability = (pid?: string) => useAction((name: string) => api.post<CapabilityTestResult>(capPath(pid, name, "/test")), () => []);

// ---- sign-in and administration ----

/** The sign-in methods the server offers (a plain fetch: the call needs no session). */
export const useAuthProviders = () =>
  useQuery({
    queryKey: qk.providers,
    queryFn: async () => {
      const r = await fetch("/auth/providers", { credentials: "same-origin" });
      if (!r.ok) throw new ApiError(r.status, "providers", "Could not load the sign-in methods.");
      return ((await r.json()) as { providers?: AuthProvider[] }).providers ?? [];
    },
    retry: 1,
    staleTime: 60_000,
  });

/** The users of the server by status; admins only. */
export const useAdminUsers = (status?: UserStatus, o: { enabled?: boolean; refetchInterval?: number } = {}) =>
  useQuery({
    queryKey: qk.adminUsers(status),
    queryFn: () => api.get<AdminUser[]>(`/admin/users${status ? `?status=${status}` : ""}`),
    enabled: o.enabled ?? true,
    refetchInterval: o.refetchInterval,
    // Sign-ups produce no feed event: the sidebar badge fetched this list when the admin loaded the app, and the Admin
    // page must not show that copy as fresh when it opens (found by the stack e2e: bob signed up, the list said "nobody").
    staleTime: 0,
    retry: false,
  });

export const useDecideUser = () =>
  useAction(
    (v: { login: string; decision: "approve" | "reject" }) => api.post<AdminUser>(`/admin/users/${encodeURIComponent(v.login)}/${v.decision}`),
    () => [["admin", "users"]],
  );

// ---- requirements ----

const reqKey = (pid: string) => ["requirements", pid] as const;
/** The project's requirements; null when this server has requirements tracking off. */
export const useRequirements = (pid: string) =>
  useQuery({
    queryKey: [...reqKey(pid), "list"],
    queryFn: async () => {
      try {
        return await api.get<Requirement[]>(`/projects/${pid}/requirements`);
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    retry: false,
  });
export const useRequirement = (pid: string, id: string) =>
  useQuery({ queryKey: [...reqKey(pid), "one", id], queryFn: () => api.get<RequirementDetail>(`/projects/${pid}/requirements/${id}`), enabled: !!id, retry: false });
export interface RequirementInput {
  title: string;
  body?: string;
  priority?: number;
  labels?: string[];
  status?: string;
}
export const useCreateRequirement = (pid: string) =>
  useAction((b: RequirementInput) => api.post<Requirement>(`/projects/${pid}/requirements`, b), () => [reqKey(pid)], "Requirement created");
export const usePatchRequirement = (pid: string) =>
  useAction((v: { id: string; patch: Partial<RequirementInput> }) => api.patch<Requirement>(`/projects/${pid}/requirements/${v.id}`, v.patch), () => [reqKey(pid), ["board", pid]]);
export const useDeleteRequirement = (pid: string) => useAction((id: string) => api.del(`/projects/${pid}/requirements/${id}`), () => [reqKey(pid)], "Requirement deleted");
export const useDispatchRequirement = (pid: string) =>
  useAction((id: string) => api.post<Requirement>(`/projects/${pid}/requirements/${id}/dispatch`, {}), () => [reqKey(pid), ["board", pid]], "Dispatched");
export const useImportRequirements = (pid: string) =>
  useAction((label: string) => api.post<RequirementImport>(`/projects/${pid}/requirements/import/github`, label ? { label } : {}), () => [reqKey(pid)]);
export const useRequirementSettings = (pid: string, enabled = true) =>
  useQuery({ queryKey: [...reqKey(pid), "settings"], queryFn: () => api.get<RequirementSettings>(`/projects/${pid}/requirements/settings`), enabled, retry: false });
export const usePutRequirementSettings = (pid: string) =>
  useAction((s: Omit<RequirementSettings, "projectId">) => api.put<RequirementSettings>(`/projects/${pid}/requirements/settings`, s), () => [reqKey(pid)], "Saved");

// ---- code hosts besides GitHub (GitLab, Gitea, plain git) ----

const hostsKey = ["git-hosts"] as const;
/** The registered hosts with the caller's own credentials; null when this server has the feature off. */
export const useGitHosts = () =>
  useQuery({
    queryKey: hostsKey,
    queryFn: async () => {
      try {
        const l = await api.get<import("./generated").GitHostList>("/git-hosts");
        return l.enabled ? l : null;
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    retry: false,
  });
export interface GitHostInput {
  name: string;
  kind: string;
  baseUrl?: string;
  sshHost?: string;
  sshPort?: number;
  knownHosts?: string[];
  serviceToken?: string;
  serviceUsername?: string;
  clearServiceToken?: boolean;
}
export const useSaveGitHost = () => useAction((h: GitHostInput) => api.post<import("./generated").GitHost>("/admin/git-hosts", h), () => [hostsKey], "Git host saved");
export const useDeleteGitHost = () => useAction((name: string) => api.del(`/admin/git-hosts/${encodeURIComponent(name)}`), () => [hostsKey], "Git host removed");
export const useScanGitHostKeys = () => useMutation({ mutationFn: (name: string) => api.post<{ knownHosts: string[] }>(`/admin/git-hosts/${encodeURIComponent(name)}/scan-keys`), onError: toastError });
export const useSetGitToken = () =>
  useAction((v: { host: string; token: string; username?: string }) => api.put(`/me/git-hosts/${encodeURIComponent(v.host)}/token`, { token: v.token, username: v.username }), () => [hostsKey], "Token saved");
export const useDeleteGitToken = () => useAction((host: string) => api.del(`/me/git-hosts/${encodeURIComponent(host)}/token`), () => [hostsKey], "Token removed");
export const useMakeGitSSHKey = () =>
  useAction((host: string) => api.post<{ publicKey: string; fingerprint: string }>(`/me/git-hosts/${encodeURIComponent(host)}/ssh-key`), () => [hostsKey], "SSH key created");
export const useDeleteGitSSHKey = () => useAction((host: string) => api.del(`/me/git-hosts/${encodeURIComponent(host)}/ssh-key`), () => [hostsKey], "SSH key removed");
/** Imports the open issues of the project's repository, whichever host it is on (GitHub, GitLab, Gitea). */
export const useImportIssues = (pid: string) =>
  useAction((label: string) => api.post<RequirementImport>(`/projects/${pid}/requirements/import/issues`, label ? { label } : {}), () => [reqKey(pid)]);
