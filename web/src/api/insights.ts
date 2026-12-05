// Queries of the Insights tab and page: what the agents delivered and what it cost (GET .../insights, GET /me/insights).
import { useQuery } from "@tanstack/react-query";
import { api } from "./client";
import type { InsightsView } from "./types";

export type { InsightsView };

export const INSIGHT_RANGES = [
  { key: "7d", label: "Last 7 days" },
  { key: "30d", label: "Last 30 days" },
  { key: "90d", label: "Last 90 days" },
] as const;

/** The caller's time zone, so a "day" is their day. */
export const localZone = () => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
};

const query = (range: string) => `range=${encodeURIComponent(range)}&tz=${encodeURIComponent(localZone())}`;

export const insightsKey = (projectId: string | undefined, range: string) => ["insights", projectId ?? "me", range] as const;

/** A project's insights; without a project, the caller's own across projects. */
export const useInsights = (projectId: string | undefined, range: string) =>
  useQuery({
    queryKey: insightsKey(projectId, range),
    queryFn: () => api.get<InsightsView>(projectId ? `/projects/${projectId}/insights?${query(range)}` : `/me/insights?${query(range)}`),
    retry: false,
    staleTime: 30_000,
  });

/** Where the exportable report of a project is served (the browser opens or saves it: the session cookie authenticates). */
export const reportUrl = (projectId: string, range: string, format: "html" | "csv" | "json", download = false) =>
  `/api/projects/${projectId}/insights/report?${query(range)}&format=${format}${download ? "&download=1" : ""}`;

/** What finished in a range: success and failure, durations, runs per day, what fails most (core/insights/runs.go). */
export interface RunCounts {
  finished: number;
  succeeded: number;
  failed: number;
  cancelled: number;
}
export interface RunDay extends RunCounts {
  day: string;
}
export interface FailingGroup {
  name: string;
  runs: number;
  failed: number;
  failureRate: number;
}
export interface RunReport extends RunCounts {
  projectId?: string;
  from: string;
  to: string;
  tz: string;
  generatedAt: string;
  inProgress: number;
  successRate: number;
  failureRate: number;
  durationMedianSec: number;
  durationP90Sec: number;
  runsPerDay: number;
  days: RunDay[];
  kinds: Record<string, RunCounts>;
  failingWorkflows: FailingGroup[];
  failingRoles: FailingGroup[];
}

/** The API path of the run insights of a project, or of the caller's own without one; html is the standalone report. */
export const runInsightsPath = (projectId: string | undefined, range: string, format?: "html") =>
  `${projectId ? `/projects/${projectId}/insights/runs` : "/me/insights/runs"}?${query(range)}${format ? `&format=${format}&download=1` : ""}`;

export const useRunInsights = (projectId: string | undefined, range: string) =>
  useQuery({
    queryKey: ["run-insights", projectId ?? "me", range],
    queryFn: () => api.get<RunReport>(runInsightsPath(projectId, range)),
    retry: false,
    staleTime: 30_000,
  });
