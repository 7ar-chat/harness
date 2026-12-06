// Intake: the open issues of a project's repositories and of its connected Linear and Jira trackers, in one list,
// each with an Investigate action that starts a session on it (see app/product/intake.go).
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { api } from "./client";
import { toastError } from "./queries";

export type IntakeSourceKind = "github" | "gitlab" | "gitea" | "git" | "linear" | "jira";

export interface IntakeSource {
  id: string;
  kind: IntakeSourceKind;
  label: string;
  count: number;
  /** Why the source could not be read this time; the other sources are still listed. */
  error?: string;
}

export interface IntakeIssue {
  source: string;
  /** The requirement origin kind: github_issue, gitlab_issue, gitea_issue, linear_issue, jira_issue. */
  kind: string;
  repo: string;
  number?: number;
  id?: string;
  /** "#12" or "ENG-12". */
  ref: string;
  title: string;
  body?: string;
  url?: string;
  author?: string;
  labels: string[];
  createdAt?: string;
  requirementId?: string;
  requirementStatus?: string;
  threadIds?: string[];
}

export interface IntakeList {
  sources: IntakeSource[];
  issues: IntakeIssue[];
}

export interface IntakeInvestigation {
  requirementId: string;
  /** The session it started (a server without the agent factory). */
  sessionId?: string;
  /** The factory task it started (the agent factory is on): the work goes through a pull request, review and budgets. */
  taskId?: string;
  created: boolean;
}

export type TrackerKind = "linear" | "jira";

export interface IntakeTracker {
  kind: TrackerKind;
  connected: boolean;
  available: boolean;
  hasToken?: boolean;
  team?: string;
  workspace?: string;
  baseUrl?: string;
  email?: string;
  project?: string;
  jql?: string;
}

export interface LinearInput {
  apiKey?: string;
  team?: string;
}

export interface JiraInput {
  baseUrl: string;
  email?: string;
  token?: string;
  project: string;
  jql?: string;
}

export const intakeKeys = {
  all: (projectId: string) => ["intake", projectId] as const,
  list: (projectId: string) => ["intake", projectId, "list"] as const,
  tracker: (projectId: string, kind: TrackerKind) => ["intake", projectId, "tracker", kind] as const,
};

/** The open issues of every source of the project. Reading them calls the trackers, so it is not refetched on focus. */
export const useIntake = (projectId: string) =>
  useQuery({
    queryKey: intakeKeys.list(projectId),
    queryFn: () => api.get<IntakeList>(`/projects/${projectId}/intake`),
    staleTime: 60_000,
    refetchOnWindowFocus: false,
    retry: false,
  });

export const useIntakeTracker = (projectId: string, kind: TrackerKind) =>
  useQuery({
    queryKey: intakeKeys.tracker(projectId, kind),
    queryFn: () => api.get<IntakeTracker>(`/projects/${projectId}/intake/${kind}`),
    retry: false,
  });

/** The body Investigate sends: the issue's identity and text, from the list. */
export const investigateBody = (i: IntakeIssue, acknowledged?: string) => ({
  kind: i.kind,
  repo: i.repo,
  number: i.number,
  id: i.id,
  title: i.title,
  body: i.body ?? "",
  url: i.url ?? "",
  author: i.author ?? "",
  labels: i.labels,
  ...(acknowledged ? { acknowledged } : {}),
});

export const useInvestigate = (projectId: string) => {
  const qc = useQueryClient();
  return useMutation({
    // acknowledged is the token of the check's answer the person saw (a 409 related_work): investigate anyway.
    mutationFn: (i: IntakeIssue & { acknowledged?: string }) => api.post<IntakeInvestigation>(`/projects/${projectId}/intake/investigate`, investigateBody(i, i.acknowledged)),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: intakeKeys.list(projectId) });
      void qc.invalidateQueries({ queryKey: ["requirements", projectId] });
    },
    onError: toastError,
  });
};

export const usePutTracker = (projectId: string, kind: TrackerKind) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (b: LinearInput | JiraInput) => api.put<IntakeTracker>(`/projects/${projectId}/intake/${kind}`, b),
    onSuccess: (t) => {
      qc.setQueryData(intakeKeys.tracker(projectId, kind), t);
      void qc.invalidateQueries({ queryKey: intakeKeys.list(projectId) });
      toast.success(`${kind === "linear" ? "Linear" : "Jira"} connected`);
    },
    onError: toastError,
  });
};

export const useDisconnectTracker = (projectId: string, kind: TrackerKind) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: () => api.del(`/projects/${projectId}/intake/${kind}`),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: intakeKeys.all(projectId) });
    },
    onError: toastError,
  });
};

/** Lower-case text an issue is searched by. */
export const issueHaystack = (i: IntakeIssue) => [i.ref, i.title, i.body ?? "", i.author ?? "", i.repo, ...i.labels].join("\n").toLowerCase();

/** The issues of one source (or all, for "all") that match every word of the query. */
export function filterIssues(issues: IntakeIssue[], source: string, query: string): IntakeIssue[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  return issues.filter((i) => (source === "all" || i.source === source) && words.every((w) => issueHaystack(i).includes(w)));
}
