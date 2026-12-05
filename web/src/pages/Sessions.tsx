// Every session the person can open, newest first, grouped by project with the personal ones last. The explorer shows only the most
// recent few and links here ("View all").
import { formatDistanceToNowStrict } from "date-fns";
import { Plus } from "lucide-react";
import { useState } from "react";
import { useOverview, useSeen } from "@/api/queries";
import type { ThreadSummary } from "@/api/types";
import { Empty, ListSkeleton, StatusDot } from "@/components/app/common";
import { useDialogs } from "@/components/app/dialogs";
import { NavLink } from "@/components/app/shell/context";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ScrollArea } from "@/components/ui/scroll-area";
import { isUnread } from "@/lib/unread";
import { cn } from "@/lib/utils";

const ago = (iso: string) => `${formatDistanceToNowStrict(new Date(iso))} ago`;
const byRecent = (a: ThreadSummary, b: ThreadSummary) => b.updatedAt.localeCompare(a.updatedAt);

function Group({ title, threads }: { title: string; threads: ThreadSummary[] }) {
  const seen = useSeen();
  return (
    <section aria-label={title} className="space-y-2">
      <h2 className="text-sm font-medium">
        {title} <span className="font-normal text-muted-foreground">· {threads.length}</span>
      </h2>
      <ul className="divide-y rounded-lg border">
        {threads.map((t) => {
          const unread = isUnread(seen, t.id, t.updatedAt);
          return (
            <li key={t.id}>
              <NavLink href={`/t/${t.id}`} className="flex items-center gap-3 p-3 outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring">
                <StatusDot status={t.status} unread={unread} />
                <span className={cn("min-w-0 flex-1 truncate text-sm", unread && "font-semibold")}>{t.title || "(untitled)"}</span>
                <span className="shrink-0 text-xs text-muted-foreground">{ago(t.updatedAt)}</span>
              </NavLink>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

export function SessionsPage() {
  const overview = useOverview();
  const { newSession } = useDialogs();
  const [q, setQ] = useState("");
  const match = (t: ThreadSummary) => t.kind !== "supervisor" && (!q.trim() || (t.title || "").toLowerCase().includes(q.trim().toLowerCase()));
  const groups = overview.data
    ? [
        ...overview.data.projects.map((p) => ({ key: p.id, title: p.name, threads: p.threads.filter(match).sort(byRecent) })),
        { key: "personal", title: "Personal", threads: overview.data.personal.filter(match).sort(byRecent) },
      ].filter((g) => g.threads.length)
    : [];
  return (
    <ScrollArea className="h-full">
      <div className="mx-auto max-w-4xl space-y-4 p-4 md:p-6">
        <div className="flex flex-wrap items-center gap-2">
          <h1 className="mr-auto text-lg font-semibold">Sessions</h1>
          <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder="Filter by title" aria-label="Filter sessions" className="h-8 w-full sm:w-56" />
          <Button size="sm" onClick={() => newSession()}>
            <Plus /> New session
          </Button>
        </div>
        {overview.isLoading ? <ListSkeleton /> : groups.length ? groups.map((g) => <Group key={g.key} title={g.title} threads={g.threads} />) : <Empty title={q ? "No session matches" : "No sessions yet"} />}
      </div>
    </ScrollArea>
  );
}
