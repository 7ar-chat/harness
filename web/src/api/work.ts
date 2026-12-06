// The work layer (app/product/work.go): every session, task, requirement and workflow run as one item with a normalised
// state, the check before creating work, and the actions on an item. The web creation routes answer 409 related_work
// with the check's result when related work blocks them; relatedOf reads it from the error.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "./client";
import { toastError } from "./queries";
import type { WorkAction, WorkCheckResult, WorkConflict, WorkDraft, WorkItem, WorkKind, WorkRelation, WorkState } from "./types";

export type { WorkCheckResult, WorkItem, WorkRelated, WorkState } from "./types";

/** The check's result carried by a 409 related_work answer (undefined for any other error). */
export function relatedOf(e: unknown): WorkCheckResult | undefined {
  if (!(e instanceof ApiError) || e.status !== 409 || e.code !== "related_work") return undefined;
  const r = (e.body as Partial<WorkConflict> | undefined)?.related;
  return r && Array.isArray(r.related) ? r : undefined;
}

/** Whether a check needs the person's acknowledgement before creating. */
export const blocking = (r: WorkCheckResult) => r.verdict === "duplicate" || r.verdict === "already_done" || r.verdict === "decided_against";

export const checkWork = (d: WorkDraft) => api.post<WorkCheckResult>("/work/check", d);

/** Sends an action to an item (POST /work/{kind}/{id}/act). */
export const actOnWork = (kind: WorkKind, id: string, a: WorkAction) => api.post<WorkItem>(`/work/${kind}/${encodeURIComponent(id)}/act`, a);

export const useActOnWork = () => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { kind: WorkKind; id: string; action: WorkAction }) => actOnWork(v.kind, v.id, v.action),
    onSuccess: () => void qc.invalidateQueries(),
    onError: toastError,
  });
};

/** The route of an item in this app: an absolute URL (https://host/#/t/1) becomes its route (/t/1). */
export function workRoute(url: string): string {
  const i = url.indexOf("#/");
  return i >= 0 ? url.slice(i + 1) : url;
}

export const RELATION_LABEL: Record<WorkRelation, string> = {
  in_progress: "Already running",
  done: "Done",
  decided_against: "Decided against",
  similar: "Similar",
};

export const WORK_STATE_LABEL: Record<WorkState, string> = {
  queued: "Queued",
  running: "Running",
  needs_you: "Needs you",
  in_review: "In review",
  idle: "Idle",
  done: "Done",
  failed: "Failed",
  cancelled: "Cancelled",
};

/** A factory task state as the normalised work state (the board and the task list show these words). */
export function taskWorkState(s: string, blocked?: boolean): WorkState {
  switch (s) {
    case "pending":
    case "ready":
      return "queued";
    case "running":
      return "running";
    case "review":
      return "in_review";
    case "blocked":
      return "needs_you";
    case "done":
      return "done";
    case "failed":
      return "failed";
    case "cancelled":
      return "cancelled";
  }
  return blocked ? "needs_you" : "queued";
}

/** A session status (ThreadStatus) as the normalised work state. */
export function sessionWorkState(status: string): WorkState {
  switch (status) {
    case "waiting_approval":
    case "waiting_input":
    case "failed":
      return "needs_you";
    case "queued":
      return "queued";
    case "running":
      return "running";
  }
  return "idle";
}
