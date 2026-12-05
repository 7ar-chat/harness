// The top row of a project page: its areas (Work, Workflows, Memory, Usage, Settings) as links. A click opens the area on the view last
// shown there. On a phone the five links share the width equally, so the row never scrolls sideways.
import { useMemoryStats } from "@/api/queries";
import { cn } from "@/lib/utils";
import { PROJECT_AREAS, areaHref } from "./areas";
import { NavLink } from "./context";

export function ProjectAreaNav({ projectId, owner, current, currentView }: { projectId: string; owner: boolean; current?: string; currentView?: string }) {
  const memPending = useMemoryStats({ project: projectId }, !!projectId).data?.pending ?? 0;
  return (
    <nav aria-label="Project areas" className="border-b">
      <ul className="flex">
        {PROJECT_AREAS.map((area) => {
          const on = area.id === current;
          const badge = area.id === "memory" && memPending ? memPending : 0;
          return (
            <li key={area.id} className="min-w-0 flex-1 sm:flex-none">
              <NavLink
                href={areaHref(area, projectId, owner, on ? currentView : undefined)}
                aria-current={on ? "page" : undefined}
                title={area.hint}
                className={cn(
                  "relative -mb-px flex items-center justify-center gap-1 border-b-2 px-0.5 py-2 text-xs font-medium outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring sm:px-3 sm:text-[13px]",
                  on ? "border-primary text-foreground" : "border-transparent text-muted-foreground hover:text-foreground",
                )}
              >
                <span className="truncate">{area.label}</span>
                {badge ? (
                  <span className="shrink-0">
                    <span className="sr-only">, {badge} memories to review</span>
                    {/* a number from a tablet up; a dot on a phone, where five labels share the width */}
                    <span aria-hidden className="hidden rounded-full bg-warning px-1.5 text-[10px] font-medium text-warning-foreground sm:inline">
                      {badge}
                    </span>
                    <span aria-hidden className="absolute right-0.5 top-1.5 size-1.5 rounded-full bg-warning sm:hidden" />
                  </span>
                ) : null}
              </NavLink>
            </li>
          );
        })}
      </ul>
    </nav>
  );
}
