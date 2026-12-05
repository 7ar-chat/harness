// The session view's Diff tab: the file edits and writes the agent made, one diff per call, optionally for one file.
import { FileDiff } from "lucide-react";
import { lazy, Suspense } from "react";
import type { Message } from "@/api/types";
import { Empty } from "@/components/app/common";
import { Button } from "@/components/ui/button";
import { fileEditOf } from "@/chat/outcome";
import { DiffStat, PathLabel } from "@/chat/parts";

const DiffBlock = lazy(() => import("@/chat/DiffBlock").then((m) => ({ default: m.DiffBlock })));

export function sessionEdits(messages: Message[]) {
  const failed = new Set(messages.flatMap((m) => (m.role === "tool" && m.error && m.toolCallId ? [m.toolCallId] : [])));
  return messages.flatMap((m) =>
    (m.toolCalls ?? []).flatMap((c) => {
      if (failed.has(c.id)) return [];
      const e = fileEditOf(c.function.name, c.function.arguments ?? "");
      return e ? [e] : [];
    }),
  );
}

export function DiffPanel({ messages, path, onShowAll }: { messages: Message[]; path?: string; onShowAll?: () => void }) {
  const all = sessionEdits(messages);
  const edits = path ? all.filter((e) => e.path === path) : all;
  if (!all.length)
    return (
      <Empty icon={<FileDiff className="size-6 text-muted-foreground/60" />} title="No edits yet">
        Changes the agent makes to files show up here as diffs.
      </Empty>
    );
  return (
    <div className="space-y-4 p-3">
      {path ? (
        <div className="flex items-center gap-2 text-xs">
          <span className="text-muted-foreground">{edits.length ? `Showing ${path}` : `No saved diff for ${path} yet`}</span>
          <Button variant="link" size="sm" className="ml-auto h-auto p-0 text-xs" onClick={onShowAll}>
            Show all files
          </Button>
        </div>
      ) : null}
      {edits.map((e, i) => (
        <section key={i} aria-label={`Edit of ${e.path}`} className="space-y-1">
          <div className="flex min-w-0 items-center gap-2 text-xs">
            <PathLabel path={e.path} />
            <DiffStat added={e.added} removed={e.removed} className="ml-auto text-[11px]" />
          </div>
          <Suspense fallback={<p className="text-xs text-muted-foreground">Loading diff…</p>}>
            <DiffBlock path={e.path} oldText={e.oldText} newText={e.newText} />
          </Suspense>
        </section>
      ))}
    </div>
  );
}
