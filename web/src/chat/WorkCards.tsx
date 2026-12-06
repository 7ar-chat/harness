// The assistant's work tools in the chat: a one-line row (what it did) and the work items of its answer as compact
// cards (title, state, owner, what it needs, link), instead of the raw text the model reads.
import { Briefcase, ChevronRight, ExternalLink, Loader2, TriangleAlert } from "lucide-react";
import { useState } from "react";
import { Badge } from "@/components/ui/badge";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { parseArgs } from "@/lib/agui";
import { cn } from "@/lib/utils";
import { workCards, workHeadline, workToolLabel, type WorkCard } from "./work";

/** An item's link in the app: the server's absolute URL, or its path under the hash router. */
export const workHref = (url: string) => (url.startsWith("/") ? `#${url}` : url);

const stateTone: Record<string, string> = {
  needs_you: "border-warning/50 bg-warning/15 text-foreground",
  running: "border-primary/30 bg-primary/10 text-foreground",
  queued: "text-muted-foreground",
  in_review: "border-primary/30 text-foreground",
  idle: "text-muted-foreground",
  done: "border-success/40 bg-success/10 text-foreground",
  failed: "border-destructive/40 bg-destructive/10 text-destructive",
  cancelled: "text-muted-foreground",
};

const words = (s: string) => s.replaceAll("_", " ");

export function WorkCardView({ card }: { card: WorkCard }) {
  return (
    <div data-kind="work-card" className="min-w-0 rounded-md border bg-background px-2.5 py-1.5 text-xs">
      <div className="flex min-w-0 items-center gap-1.5">
        {card.state ? (
          <Badge variant="outline" className={cn("shrink-0 px-1.5 py-0 text-[10px] font-medium", stateTone[card.state])}>
            {words(card.state)}
            {card.need ? `: ${words(card.need)}` : ""}
          </Badge>
        ) : null}
        <span className="min-w-0 truncate font-medium text-foreground" title={card.title}>
          {card.title || `${card.kind} ${card.id}`}
        </span>
        {card.url ? (
          <a href={workHref(card.url)} className="ml-auto shrink-0 text-muted-foreground hover:text-foreground" aria-label={`Open ${card.title || card.id}`}>
            <ExternalLink className="size-3.5" />
          </a>
        ) : null}
      </div>
      <div className="mt-0.5 flex flex-wrap gap-x-2 text-[11px] text-muted-foreground">
        <span>{card.kind}</span>
        {card.project ? <span>{card.project}</span> : null}
        {card.owner ? <span>{card.owner}</span> : null}
        {card.when ? <span>{card.when}</span> : null}
        {card.pr ? <span>{card.pr}</span> : null}
      </div>
      {card.detail || card.webOnly ? (
        <p className="mt-0.5 line-clamp-2 break-words text-[11px]">
          {card.detail}
          {card.webOnly ? <span className="ml-1 font-medium text-warning">web only</span> : null}
        </p>
      ) : null}
    </div>
  );
}

const resultText = (result: unknown) => (typeof result === "string" ? result : result === undefined ? "" : JSON.stringify(result));

/** One work tool call: its verb and headline, then the cards of its answer; the raw answer is a click away. */
export function WorkToolRow({ toolName, argsText, result, isError }: { toolName: string; argsText?: string; result?: unknown; isError?: boolean }) {
  const [open, setOpen] = useState(false);
  const text = resultText(result);
  const cards = isError ? [] : workCards(toolName, text);
  const headline = isError ? text.split("\n")[0] : workHeadline(toolName, text);
  const args = parseArgs(argsText ?? "");
  const query = typeof args.query === "string" ? `“${args.query}”` : typeof args.title === "string" ? `“${args.title}”` : typeof args.action === "string" ? args.action : "";
  const pending = result === undefined && !isError;
  return (
    <div data-kind="work" className="my-1 space-y-1">
      <Collapsible open={open} onOpenChange={setOpen}>
        <CollapsibleTrigger className="group flex w-full min-w-0 items-center gap-2 rounded-md px-2 py-1 text-left text-xs hover:bg-muted/60">
          <ChevronRight className="size-3 shrink-0 text-muted-foreground transition-transform group-data-[state=open]:rotate-90" />
          {pending ? <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" /> : isError ? <TriangleAlert className="size-3.5 shrink-0 text-destructive" /> : <Briefcase className="size-3.5 shrink-0 text-muted-foreground" />}
          <span className={cn("shrink-0 font-medium", isError && "text-destructive")}>{workToolLabel(toolName)}</span>
          {query ? <span className="min-w-0 truncate text-muted-foreground">{query}</span> : null}
          {headline ? <span className={cn("ml-auto min-w-0 truncate pl-2 text-muted-foreground", isError && "text-destructive")}>{headline}</span> : null}
        </CollapsibleTrigger>
        <CollapsibleContent className="px-2 pb-1">
          {text ? <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-md bg-muted/70 p-2 font-mono text-[11px] leading-relaxed">{text}</pre> : null}
        </CollapsibleContent>
      </Collapsible>
      {cards.length ? (
        <div className="ml-5 grid gap-1">
          {cards.slice(0, 8).map((c) => (
            <WorkCardView key={`${c.kind}/${c.id}`} card={c} />
          ))}
          {cards.length > 8 ? <p className="px-1 text-[11px] text-muted-foreground">and {cards.length - 8} more</p> : null}
        </div>
      ) : null}
    </div>
  );
}
