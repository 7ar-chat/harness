// Settings: one page that lists everything that is yours across every project (and the server's administration for admins), as cards
// that open the existing pages. The pages keep their own routes, so old links still work.
import { Bot, BookOpen, Brain, Briefcase, CalendarClock, Plug, Shield, Sparkles, UserCog, Wrench, type LucideIcon } from "lucide-react";
import { useMe } from "@/api/queries";
import { NavLink } from "@/components/app/shell/context";
import { ScrollArea } from "@/components/ui/scroll-area";
import { useUseCases } from "@/lib/useCases";

interface Entry {
  href: string;
  title: string;
  text: string;
  icon: LucideIcon;
}

const ENTRIES: Entry[] = [
  { href: "/profile", title: "Profile", text: "Your account, preferences and personal notifications", icon: UserCog },
  { href: "/schedules", title: "Schedules", text: "Prompts and workflows you run on a timer", icon: CalendarClock },
  { href: "/references", title: "References", text: "Your library of documents agents can read", icon: BookOpen },
  { href: "/connectors", title: "Connectors", text: "Accounts and services your agents can use", icon: Plug },
  { href: "/capabilities", title: "Capabilities", text: "Your tools and skills, in every project", icon: Wrench },
  { href: "/roles", title: "Roles", text: "Your own agent setups: instructions, model and tools", icon: Bot },
  { href: "/memory", title: "Memory", text: "What your assistant remembers about you", icon: Brain },
  { href: "/insights", title: "Insights", text: "What the agents delivered for you", icon: Sparkles },
];

function Card({ e }: { e: Entry }) {
  const Icon = e.icon;
  return (
    <li>
      <NavLink href={e.href} className="flex h-full items-start gap-3 rounded-lg border bg-card p-4 outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring">
        <Icon className="mt-0.5 size-5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="min-w-0">
          <span className="block text-sm font-medium">{e.title}</span>
          <span className="block text-xs text-muted-foreground">{e.text}</span>
        </span>
      </NavLink>
    </li>
  );
}

export function SettingsHubPage() {
  const isAdmin = !!useMe().data?.admin;
  const jobs = useUseCases().some((u) => u.route === "/jobs");
  const entries = [
    ...(jobs ? [{ href: "/jobs", title: "Jobs", text: "The job search assistant: openings found from your CV", icon: Briefcase }] : []),
    ...ENTRIES,
    ...(isAdmin ? [{ href: "/admin", title: "Admin", text: "People, approvals and the server's configuration", icon: Shield }] : []),
  ];
  return (
    <ScrollArea className="h-full">
      <div className="mx-auto max-w-4xl space-y-4 p-4 md:p-6">
        <div>
          <h1 className="text-lg font-semibold">Settings</h1>
          <p className="text-sm text-muted-foreground">Yours across every project. A project's own settings are in its Settings tab.</p>
        </div>
        <ul aria-label="Settings" className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {entries.map((e) => (
            <Card key={e.href} e={e} />
          ))}
        </ul>
      </div>
    </ScrollArea>
  );
}
