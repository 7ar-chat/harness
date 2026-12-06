// "Related work found": what the server's check found before creating work (someone is already on it, it was done, the
// team decided against it), with a way to open each item, add to one that is running, or create anyway. Every web
// creation flow uses it: the server answers 409 related_work with the check's result, and "Create anyway" resubmits
// with the result's token as "acknowledged".
import { useCallback, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { relatedOf, RELATION_LABEL, useActOnWork, workRoute, type WorkCheckResult, type WorkRelated } from "@/api/work";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { NavLink } from "./shell/context";

const VERDICT_TEXT: Record<string, string> = {
  duplicate: "Someone is already working on this.",
  already_done: "This looks done already.",
  decided_against: "The team decided against this.",
  related: "Related work exists.",
};

const relationVariant = (r: WorkRelated["relation"]) => (r === "decided_against" ? "destructive" : r === "similar" ? "outline" : "secondary");

/** Whether "Add to it" can deliver a message to the item: a session, or a task whose agent is running. */
const canAddTo = (r: WorkRelated) =>
  r.relation === "in_progress" && !!r.item && (r.item.kind === "session" ? r.item.state === "idle" || r.item.state === "running" : r.item.kind === "task" && r.item.state === "running");

export interface RelatedWorkDialogProps {
  result: WorkCheckResult | null;
  /** The text of the work being created: what "Add to it" sends to the running item. */
  text?: string;
  onCreateAnyway: (token: string) => void;
  onClose: () => void;
  pending?: boolean;
}

export function RelatedWorkDialog({ result, text, onCreateAnyway, onClose, pending }: RelatedWorkDialogProps) {
  const act = useActOnWork();
  const add = (r: WorkRelated) => {
    if (!r.item || !text) return;
    act.mutate(
      { kind: r.item.kind, id: r.item.id, action: { kind: "steer", text } },
      {
        onSuccess: () => {
          toast.success(`Added to "${r.item!.title || "the session"}"`);
          onClose();
        },
      },
    );
  };
  return (
    <Dialog open={!!result} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90svh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Related work found</DialogTitle>
          <DialogDescription>{result ? VERDICT_TEXT[result.verdict] ?? "" : ""} Open it, add to it, or create yours anyway.</DialogDescription>
        </DialogHeader>
        <ul className="space-y-2" aria-label="Related work">
          {(result?.related ?? []).map((r, i) => (
            <li key={r.item ? `${r.item.kind}:${r.item.id}` : r.memory ? `m:${r.memory.id}` : i} className="space-y-1 rounded-md border p-3 text-sm">
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant={relationVariant(r.relation)}>{RELATION_LABEL[r.relation] ?? r.relation}</Badge>
                {r.item ? <span className="min-w-0 flex-1 truncate font-medium">{r.item.title || "Untitled session"}</span> : <span className="flex-1 font-medium">Project memory</span>}
              </div>
              <p className="text-muted-foreground">{r.why}</p>
              {r.memory && r.relation === "decided_against" ? <p className="whitespace-pre-wrap rounded bg-muted p-2 text-xs">{r.memory.text}</p> : null}
              {r.item ? (
                <div className="flex flex-wrap items-center gap-2 pt-1">
                  {r.item.owner ? <span className="text-xs text-muted-foreground">Owner: {r.item.owner}</span> : null}
                  <span className="flex-1" />
                  <Button asChild size="sm" variant="outline">
                    <NavLink href={workRoute(r.item.url)} onNavigate={onClose}>
                      Open it
                    </NavLink>
                  </Button>
                  {canAddTo(r) && text ? (
                    <Button size="sm" variant="outline" disabled={act.isPending} onClick={() => add(r)}>
                      Add to it
                    </Button>
                  ) : null}
                </div>
              ) : null}
            </li>
          ))}
        </ul>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button disabled={pending || !result} onClick={() => result && onCreateAnyway(result.token ?? "")}>
            Create anyway
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

interface Pending {
  result: WorkCheckResult;
  text?: string;
  retry: (token: string) => void;
}

/**
 * The dialog as a hook for a create flow: catch(e, retry, text) opens it when e is a 409 related_work (and reports
 * whether it did); "Create anyway" calls retry with the token. show() opens it for a result the flow checked itself.
 */
export function useRelatedWork(pending?: boolean): {
  catch: (e: unknown, retry: (token: string) => void, text?: string) => boolean;
  show: (result: WorkCheckResult, retry: (token: string) => void, text?: string) => void;
  dialog: ReactNode;
} {
  const [st, setSt] = useState<Pending | null>(null);
  const show = useCallback((result: WorkCheckResult, retry: (token: string) => void, text?: string) => setSt({ result, retry, text }), []);
  const catch_ = useCallback(
    (e: unknown, retry: (token: string) => void, text?: string) => {
      const r = relatedOf(e);
      if (!r) return false;
      show(r, retry, text);
      return true;
    },
    [show],
  );
  const dialog = (
    <RelatedWorkDialog
      result={st?.result ?? null}
      text={st?.text}
      pending={pending}
      onClose={() => setSt(null)}
      onCreateAnyway={(token) => {
        const retry = st?.retry;
        setSt(null);
        retry?.(token);
      }}
    />
  );
  return { catch: catch_, show, dialog };
}
