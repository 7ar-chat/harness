// The assistant's watcher settings (beside the assistant's chat): whether it watches your work, when a session counts as
// stuck, when its batches are sent (as things happen, hourly, or once a day at your hour, in your time zone), quiet hours,
// and the chats they reach (your linked Telegram and Slack).
import { useEffect, useRef, useState } from "react";
import { useConnectors, useSaveSupervisorSettings, useSupervisorSettings } from "@/api/queries";
import { localZone } from "@/api/insights";
import type { SupervisorSettings } from "@/api/types";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";

const SELECT = "h-7 rounded-md border border-input bg-background px-1.5 text-xs shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";
const hour = (h: number) => `${String(h).padStart(2, "0")}:00`;

function HourSelect({ value, label, onChange }: { value: number; label: string; onChange: (h: number) => void }) {
  return (
    <select aria-label={label} className={SELECT} value={value} onChange={(e) => onChange(Number(e.target.value))}>
      {Array.from({ length: 24 }, (_, h) => (
        <option key={h} value={h}>
          {hour(h)}
        </option>
      ))}
    </select>
  );
}

/** The chats the watcher's batches reach: the linked Telegram and Slack connectors. */
function LinkedChats() {
  const chats = (useConnectors().data ?? []).filter((c) => (c.kind === "telegram" || c.kind === "slack") && c.connected);
  if (!chats.length)
    return (
      <p className="text-muted-foreground">
        Only here: no chat is linked.{" "}
        <a href="/#/connectors" className="text-primary underline underline-offset-2">
          Link Telegram or Slack
        </a>{" "}
        to get them where you are.
      </p>
    );
  return (
    <p className="text-muted-foreground">
      Also sent to:{" "}
      {chats.map((c, i) => (
        <span key={c.kind}>
          {i ? ", " : ""}
          <span className="font-medium text-foreground">{c.kind === "slack" ? "Slack" : "Telegram"}</span>
          {c.label || c.account ? ` (${c.label || c.account})` : ""}
        </span>
      ))}
      . Reply there and your assistant acts.
    </p>
  );
}

export function SupervisorSettingsBar() {
  const server = useSupervisorSettings().data;
  const save = useSaveSupervisorSettings();
  // Edits not yet reflected by the server copy: every save carries all of them, so two quick changes (say the quiet-hours
  // "from" and "until") never overwrite each other with a stale copy. The draft goes once the server shows it, or when a
  // save fails.
  const [draft, setDraft] = useState<Partial<SupervisorSettings>>({});
  const latest = useRef<Partial<SupervisorSettings>>({});
  const drop = () => {
    latest.current = {};
    setDraft({});
  };
  useEffect(() => {
    if (!server || !Object.keys(latest.current).length) return;
    const shown = Object.entries(latest.current).every(([k, v]) => server[k as keyof SupervisorSettings] === v);
    if (shown) drop();
  }, [server]);
  if (!server) return null;
  const s: SupervisorSettings = { ...server, ...draft };
  const tz = s.timezone || localZone();
  const put = (patch: Partial<SupervisorSettings>) => {
    latest.current = { ...latest.current, ...patch };
    setDraft(latest.current);
    save.mutateAsync({ ...server, timezone: tz, ...latest.current }).catch(drop);
  };
  const digest = s.digest || "immediate";
  const quiet = s.quietFrom !== s.quietTo;
  return (
    <div className="space-y-2 text-xs">
      <div className="flex flex-wrap items-center gap-3">
        <label className="flex items-center gap-2">
          <Switch checked={s.watch} onCheckedChange={(watch) => put({ watch })} aria-label="Watch my sessions for me" /> Watch my work for me
        </label>
        <label className="flex items-center gap-2">
          Stuck after
          <Input type="number" min={1} defaultValue={s.stuckMinutes} className="h-7 w-16" aria-label="Stuck minutes" onBlur={(e) => Number(e.target.value) > 0 && Number(e.target.value) !== s.stuckMinutes && put({ stuckMinutes: Number(e.target.value) })} />
          min
        </label>
      </div>
      {s.watch ? (
        <>
          <div className="flex flex-wrap items-center gap-2">
            <span>Tell me</span>
            <select aria-label="Digest" className={SELECT} value={digest} onChange={(e) => put({ digest: e.target.value })}>
              <option value="immediate">as it happens</option>
              <option value="hourly">every hour</option>
              <option value="daily">once a day</option>
            </select>
            {digest === "daily" ? (
              <>
                <span>at</span>
                <HourSelect value={s.digestHour} label="Digest hour" onChange={(digestHour) => put({ digestHour })} />
              </>
            ) : null}
            <span className="text-muted-foreground">({tz})</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <label className="flex items-center gap-2">
              <Switch checked={quiet} onCheckedChange={(on) => put(on ? { quietFrom: 22, quietTo: 7 } : { quietFrom: 0, quietTo: 0 })} aria-label="Quiet hours" /> Quiet hours
            </label>
            {quiet ? (
              <>
                <HourSelect value={s.quietFrom} label="Quiet from" onChange={(quietFrom) => put({ quietFrom })} />
                <span>to</span>
                <HourSelect value={s.quietTo} label="Quiet until" onChange={(quietTo) => put({ quietTo })} />
              </>
            ) : null}
          </div>
          <LinkedChats />
        </>
      ) : null}
    </div>
  );
}
