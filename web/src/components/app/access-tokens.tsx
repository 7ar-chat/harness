// Personal access tokens and how to connect an MCP client (Profile, "Access tokens"). A token acts as the person from
// any MCP client; the server keeps only its hash, so it is shown once, right after it is created.
import { Check, Copy, KeyRound, Plug, Trash2 } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { isUnsupported } from "@/api/client";
import { useAccessTokens, useCreateAccessToken, useRevokeAccessToken } from "@/api/tokens";
import type { AccessToken } from "@/api/types";
import { Spinner } from "@/components/app/common";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const EXPIRY: [string, number][] = [
  ["30 days", 30],
  ["90 days", 90],
  ["1 year", 366],
  ["Never", 0],
];

const PLACEHOLDER = "<your token>";

const day = (iso?: string) => (iso ? new Date(iso).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" }) : "");

/** The client setups, with the endpoint and the token (or a placeholder) filled in. */
export function setupSnippets(url: string, token: string) {
  return {
    claudeCode: `claude mcp add --transport http 7ar ${url} --header "Authorization: Bearer ${token}"`,
    claudeDesktop: JSON.stringify(
      { mcpServers: { "7ar": { command: "npx", args: ["-y", "mcp-remote", url, "--header", "Authorization:${AUTH_HEADER}"], env: { AUTH_HEADER: `Bearer ${token}` } } } },
      null,
      2,
    ),
    generic: JSON.stringify({ mcpServers: { "7ar": { type: "http", url, headers: { Authorization: `Bearer ${token}` } } } }, null, 2),
  };
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const [done, setDone] = useState(false);
  return (
    <Button
      type="button"
      size="sm"
      variant="outline"
      aria-label={label}
      onClick={() =>
        void navigator.clipboard?.writeText(text).then(
          () => {
            setDone(true);
            toast.success("Copied");
            setTimeout(() => setDone(false), 1500);
          },
          () => toast.error("Could not copy"),
        )
      }
    >
      {done ? <Check aria-hidden /> : <Copy aria-hidden />} Copy
    </Button>
  );
}

function Snippet({ title, hint, text }: { title: string; hint?: string; text: string }) {
  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-sm font-medium">{title}</h3>
        <CopyButton text={text} label={`Copy the ${title} setup`} />
      </div>
      {hint ? <p className="text-xs text-muted-foreground">{hint}</p> : null}
      <pre tabIndex={0} className="overflow-x-auto rounded-md border bg-muted p-3 font-mono text-xs whitespace-pre focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" aria-label={`${title} setup`}>
        {text}
      </pre>
    </div>
  );
}

function TokenRow({ t }: { t: AccessToken }) {
  const revoke = useRevokeAccessToken();
  const state = t.revokedAt ? "revoked" : !t.active ? "expired" : null;
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b py-3 last:border-b-0" aria-label={t.name}>
      <div className="min-w-0 flex-1 space-y-0.5">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-medium">{t.name}</span>
          <code className="text-xs text-muted-foreground">{t.hint}…</code>
          {state ? <Badge variant="secondary">{state}</Badge> : null}
        </div>
        <p className="text-xs text-muted-foreground">
          Created {day(t.createdAt)} · {t.lastUsedAt ? `last used ${day(t.lastUsedAt)}` : "never used"}
          {t.expiresAt ? ` · ${t.active ? "expires" : "expired"} ${day(t.expiresAt)}` : " · no expiry"}
        </p>
      </div>
      {t.active ? (
        <Button size="sm" variant="ghost" disabled={revoke.isPending} onClick={() => revoke.mutate(t.id, { onSuccess: () => toast.success("Token revoked") })} aria-label={`Revoke ${t.name}`}>
          <Trash2 aria-hidden /> Revoke
        </Button>
      ) : null}
    </li>
  );
}

export function AccessTokensCard() {
  const list = useAccessTokens();
  const create = useCreateAccessToken();
  const [name, setName] = useState("");
  const [days, setDays] = useState(90);
  const [secret, setSecret] = useState<string | null>(null);

  if (list.error && isUnsupported(list.error)) return null;
  const url = list.data?.mcpUrl ?? "";
  const snippets = setupSnippets(url || `${location.origin}/mcp`, secret ?? PLACEHOLDER);
  const tokens = list.data?.tokens ?? [];
  const active = tokens.filter((t) => t.active);
  const inactive = tokens.filter((t) => !t.active);

  return (
    <Card>
      <CardHeader>
        {/* a real heading (CardTitle is a div): the snippets' h3 headings come under it, after the page's h1 */}
        <h2 data-slot="card-title" className="flex items-center gap-2 leading-none font-semibold">
          <Plug className="size-4" /> Access tokens · Connect an MCP client
        </h2>
        <CardDescription>
          Control your agents from Claude Desktop, Claude Code, Cursor or any MCP client: see what waits for you, start work and act on it. A token acts as you; approvals from a chat are limited by each project's remote-approval setting.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-6">
        {list.isLoading ? <Spinner /> : null}
        {list.data && !url ? <p className="text-sm text-muted-foreground">The MCP endpoint is not enabled on this server yet; tokens you create will work once it is.</p> : null}

        <form
          className="flex flex-wrap items-end gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            create.mutate(
              { name: name.trim(), expiresInDays: days || undefined },
              {
                onSuccess: (c) => {
                  setSecret(c.token);
                  setName("");
                },
              },
            );
          }}
        >
          <div className="min-w-48 flex-1 space-y-1.5">
            <Label htmlFor="tok-name">Token name</Label>
            <Input id="tok-name" placeholder="e.g. Claude Desktop on my laptop" value={name} maxLength={80} onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="tok-exp">Expires</Label>
            <select id="tok-exp" value={days} onChange={(e) => setDays(Number(e.target.value))} className="h-9 rounded-md border bg-background px-2 text-sm">
              {EXPIRY.map(([label, d]) => (
                <option key={d} value={d}>
                  {label}
                </option>
              ))}
            </select>
          </div>
          <Button type="submit" disabled={!name.trim() || create.isPending}>
            {create.isPending ? <Spinner /> : <KeyRound />} Create token
          </Button>
        </form>

        {secret ? (
          <div role="status" className="space-y-2 rounded-lg border border-amber-500/50 bg-amber-500/5 p-3">
            <p className="text-sm font-medium">Copy your new token now. It is not shown again.</p>
            <div className="flex gap-2">
              <Input readOnly aria-label="New token" value={secret} className="font-mono text-xs" onFocus={(e) => e.currentTarget.select()} />
              <CopyButton text={secret} label="Copy the new token" />
            </div>
            <p className="text-xs text-muted-foreground">The setups below now include it.</p>
          </div>
        ) : null}

        {tokens.length ? (
          <section aria-label="Your tokens">
            <h3 className="text-sm font-medium">Your tokens</h3>
            <ul aria-label="Access tokens">
              {[...active, ...inactive].map((t) => (
                <TokenRow key={t.id} t={t} />
              ))}
            </ul>
          </section>
        ) : list.data ? (
          <p className="text-sm text-muted-foreground">No tokens yet.</p>
        ) : null}

        <section aria-label="Connect a client" className="space-y-4 border-t pt-4">
          <Snippet title="Claude Code" text={snippets.claudeCode} />
          <Snippet title="Claude Desktop" hint="In claude_desktop_config.json (Settings, Developer, Edit config); needs Node.js for mcp-remote." text={snippets.claudeDesktop} />
          <Snippet title="Other MCP clients" hint="Cursor and other clients that speak Streamable HTTP: the endpoint and the header." text={snippets.generic} />
        </section>
      </CardContent>
    </Card>
  );
}
