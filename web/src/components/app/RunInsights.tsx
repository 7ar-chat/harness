// Run insights on the Usage page: how reliably and how fast the factory tasks and workflow runs finish, in the same
// range as the usage above, with the report downloadable as a standalone HTML page (rendered by the server).
import { Download } from "lucide-react";
import { useState } from "react";
import { downloadText, isUnsupported } from "@/api/client";
import { runInsightsPath, useRunInsights, type FailingGroup, type RunDay } from "@/api/insights";
import { ErrorState, ListSkeleton } from "@/components/app/common";
import { Button } from "@/components/ui/button";

const pct = (r: number) => `${Math.round(r * 100)}%`;

/** Seconds as "45s", "12m", "3h 10m", "2d 4h". */
export function duration(sec: number) {
  if (!sec || sec < 1) return "–";
  if (sec < 60) return `${Math.round(sec)}s`;
  const m = Math.round(sec / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 24) return m % 60 ? `${h}h ${m % 60}m` : `${h}h`;
  const d = Math.floor(h / 24);
  return h % 24 ? `${d}d ${h % 24}h` : `${d}d`;
}

/** The insights range of a usage range: day is the last day, week 7 days, month the calendar month so far. */
export function insightsRangeOf(usageRange: string, today: string = new Date().toISOString().slice(0, 10)) {
  if (usageRange === "day") return "1d";
  if (usageRange === "week") return "7d";
  if (usageRange === "month") return `${today.slice(0, 8)}01..${today}`;
  return usageRange; // FROM..TO
}

function Tile({ label, value, hint }: { label: string; value: string; hint?: string }) {
  return (
    <div className="rounded-lg border p-3">
      <div className="text-xs text-muted-foreground">{label}</div>
      <div className="mt-1 text-xl font-semibold tabular-nums">{value}</div>
      {hint ? <div className="mt-0.5 text-xs text-muted-foreground">{hint}</div> : null}
    </div>
  );
}

/** Finished runs per day, stacked: succeeded, failed, cancelled. */
export function RunDayChart({ days }: { days: RunDay[] }) {
  if (!days.length) return null;
  const W = 640;
  const H = 150;
  const pad = { l: 8, r: 8, t: 8, b: 22 };
  const peak = Math.max(1, ...days.map((d) => d.finished));
  const bw = (W - pad.l - pad.r) / days.length;
  const scale = (H - pad.t - pad.b) / peak;
  const total = days.reduce((s, d) => s + d.finished, 0);
  return (
    <figure className="rounded-lg border p-3">
      <figcaption className="mb-1 flex flex-wrap items-baseline justify-between gap-2 text-xs text-muted-foreground">
        <span>Finished runs per day</span>
        <span className="flex items-center gap-3">
          <span className="flex items-center gap-1"><span className="size-2 rounded-full bg-success" aria-hidden />succeeded</span>
          <span className="flex items-center gap-1"><span className="size-2 rounded-full bg-destructive" aria-hidden />failed</span>
          <span className="flex items-center gap-1"><span className="size-2 rounded-full bg-muted-foreground" aria-hidden />cancelled</span>
          <span>peak {peak}</span>
        </span>
      </figcaption>
      <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={`Finished runs per day, ${days.length} days, ${total} runs, peak ${peak}`} className="h-36 w-full">
        <line x1={pad.l} x2={W - pad.r} y1={H - pad.b} y2={H - pad.b} className="stroke-border" />
        {days.map((d, i) => {
          const x = pad.l + i * bw + bw * 0.15;
          const w = bw * 0.7;
          const hs = d.succeeded * scale;
          const hf = d.failed * scale;
          const hc = d.cancelled * scale;
          const base = H - pad.b;
          return (
            <g key={d.day}>
              <title>{`${d.day}: ${d.finished} finished, ${d.succeeded} succeeded, ${d.failed} failed, ${d.cancelled} cancelled`}</title>
              <rect x={x} y={base - hs} width={w} height={hs} className="fill-success" />
              <rect x={x} y={base - hs - hf} width={w} height={hf} className="fill-destructive" />
              <rect x={x} y={base - hs - hf - hc} width={w} height={hc} className="fill-muted-foreground" />
            </g>
          );
        })}
        <text x={pad.l} y={H - 6} className="fill-muted-foreground text-[10px]">
          {days[0]!.day}
        </text>
        {days.length > 1 ? (
          <text x={W - pad.r} y={H - 6} textAnchor="end" className="fill-muted-foreground text-[10px]">
            {days[days.length - 1]!.day}
          </text>
        ) : null}
      </svg>
    </figure>
  );
}

function Failing({ title, what, rows, empty }: { title: string; what: string; rows: FailingGroup[]; empty: string }) {
  return (
    <section className="rounded-lg border" aria-label={title}>
      <h3 className="border-b px-3 py-2 text-sm font-medium">{title}</h3>
      {rows.length ? (
        <table className="w-full text-sm">
          <thead className="text-left text-xs text-muted-foreground">
            <tr>
              <th className="px-3 py-1.5 font-normal">{what}</th>
              <th className="px-3 py-1.5 text-right font-normal">Failed</th>
              <th className="px-3 py-1.5 text-right font-normal">Rate</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((g) => (
              <tr key={g.name} className="border-t">
                <td className="max-w-48 truncate px-3 py-1.5">{g.name}</td>
                <td className="px-3 py-1.5 text-right tabular-nums">
                  {g.failed} of {g.runs}
                </td>
                <td className="px-3 py-1.5 text-right tabular-nums">{pct(g.failureRate)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="px-3 py-2 text-sm text-muted-foreground">{empty}</p>
      )}
    </section>
  );
}

/** The run insights of a project (`projectId`), or the caller's own; `range` is an insights range (7d, FROM..TO). */
export function RunInsights({ projectId, range }: { projectId?: string; range: string }) {
  const q = useRunInsights(projectId, range);
  const [exporting, setExporting] = useState(false);
  const [exportError, setExportError] = useState("");
  if (q.error && isUnsupported(q.error)) return null; // no factory and no workflows on this server
  const r = q.data;
  const exportReport = async () => {
    setExporting(true);
    setExportError("");
    try {
      await downloadText(runInsightsPath(projectId, range, "html"), `run-insights-${projectId ?? "me"}-${range.replace(/[^0-9a-z.-]/gi, "_")}.html`);
    } catch (e) {
      setExportError(e instanceof Error ? e.message : "Export failed.");
    } finally {
      setExporting(false);
    }
  };
  return (
    <section className="space-y-3" aria-label="Run insights">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-sm font-medium">Runs</h2>
        <Button size="sm" variant="outline" disabled={!r || exporting} onClick={() => void exportReport()}>
          <Download /> Export
        </Button>
      </div>
      {exportError ? (
        <p role="alert" className="text-xs text-destructive">
          {exportError}
        </p>
      ) : null}
      {q.isLoading ? (
        <ListSkeleton rows={2} />
      ) : q.error || !r ? (
        <ErrorState error={q.error} retry={() => void q.refetch()} />
      ) : (
        <>
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <Tile label="Success rate" value={r.finished ? pct(r.successRate) : "–"} hint={`${r.succeeded} of ${r.finished} finished`} />
            <Tile label="Failure rate" value={r.finished ? pct(r.failureRate) : "–"} hint={`${r.failed} failed, ${r.cancelled} cancelled`} />
            <Tile label="Duration (median / p90)" value={`${duration(r.durationMedianSec)} / ${duration(r.durationP90Sec)}`} hint="from creation to finish" />
            <Tile label="Runs per day" value={r.runsPerDay.toFixed(1)} hint={`${r.inProgress} in progress`} />
          </div>
          <RunDayChart days={r.days} />
          <div className="grid gap-3 md:grid-cols-2">
            <Failing title="Workflows that fail most" what="Workflow" rows={r.failingWorkflows} empty="No workflow run failed in this period." />
            <Failing title="Roles that fail most" what="Role" rows={r.failingRoles} empty="No factory task failed in this period." />
          </div>
          <p className="text-xs text-muted-foreground">
            A run is a factory task or a workflow run, counted on the day it finished. Rates are shares of the finished runs; a cancelled run is neither a success nor a failure.
          </p>
        </>
      )}
    </section>
  );
}
