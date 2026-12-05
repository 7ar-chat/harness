import type { ModelInfo } from "@/api/types";
import type { Usage } from "@/lib/agui";
import { formatUsd } from "@/lib/money";

const k = (n: number) => (n >= 1000 ? `${(n / 1000).toFixed(1)}k` : String(n));

/** The run's cost: the reported one, else an estimate from the model's price (only for a priced model). */
function costOf(u: Usage, info?: ModelInfo): number | undefined {
  const inT = u.inputTokens ?? 0;
  const outT = u.outputTokens ?? 0;
  return u.costUsd ?? (info?.priced && info.inputPerToken !== undefined ? inT * info.inputPerToken + outT * (info.outputPerToken ?? 0) : undefined);
}

export function formatUsage(u?: Usage, info?: ModelInfo): string {
  if (!u) return "";
  const inT = u.inputTokens ?? 0;
  const outT = u.outputTokens ?? 0;
  const parts = [`${k(inT)} in`, `${k(outT)} out`];
  if (inT && u.cachedInputTokens) parts.push(`${Math.round((u.cachedInputTokens * 100) / inT)}% cached`);
  const cost = costOf(u, info);
  if (cost) parts.push(formatUsd(cost));
  if (u.contextTokens && u.contextWindow) parts.push(`ctx ${Math.round((u.contextTokens * 100) / u.contextWindow)}%`);
  return parts.join(" · ");
}

/** The short form for the session's outcome strip: "13.2k tokens · $0.04"; "" without usage. */
export function compactUsage(u?: Usage, info?: ModelInfo): string {
  if (!u) return "";
  const total = u.totalTokens || (u.inputTokens ?? 0) + (u.outputTokens ?? 0);
  if (!total) return "";
  const cost = costOf(u, info);
  return [`${k(total)} ${total === 1 ? "token" : "tokens"}`, cost ? formatUsd(cost) : ""].filter(Boolean).join(" · ");
}
