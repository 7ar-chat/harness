// The chat window: assistant-ui renders messages, composer and autoscroll; the transcript comes from useChat.
import { blocking, checkWork } from "@/api/work";
import { useRelatedWork } from "@/components/app/RelatedWork";
import {
  AssistantRuntimeProvider, AttachmentPrimitive, ComposerPrimitive, MessagePrimitive, SimpleImageAttachmentAdapter, ThreadPrimitive, useAui, useAuiState, useExternalStoreRuntime,
  type AppendMessage,
} from "@assistant-ui/react";
import { Bot, Eye, Loader2, Paperclip, Send, Sparkles, X } from "lucide-react";
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { api } from "@/api/client";
import { useCommands, useMarkSeen } from "@/api/queries";
import type { Attachment, Author, Command } from "@/api/types";
import { UserAvatar } from "@/components/app/common";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import type { RunPhase, Usage } from "@/lib/agui";
import { plural, sessionOutcome, type SessionOutcome } from "./outcome";
import { toThreadMessage, type MessageCustom } from "./convert";
import { MarkdownText, MemoryLinkContext, MemoryNote, PlainText, Reasoning, ToolCard, ToolGroup } from "./parts";
import { MentionChips, MentionPicker, useMention, useMentionItems, type MentionItem } from "./MentionPicker";
import { InterruptCard } from "./Prompts";
import { ArtifactCard, ArtifactContext, type PublishedItem } from "./artifacts";
import { QueueCard, useQueue } from "./queue";
import { useChat, type RunSettings } from "./useChat";
import { formatUsage } from "./usage";
import { format } from "date-fns";
import type { ModelInfo } from "@/api/types";
import type { ChatMessage } from "./model";

const adapter = new SimpleImageAttachmentAdapter();

/** Who wrote a message, as the transcript names them: a person, someone's assistant acting for them, or the watcher. */
export interface Speaker {
  kind: "human" | "assistant" | "watcher";
  name: string;
  /** The person behind it: the human, or the one an assistant acts for. */
  login?: string;
  avatarUrl?: string;
  self: boolean;
}

/** One clear name per author: "You", "Bob Roe", "Your assistant", "Carol's assistant", "Watcher"; never the role twice. */
export function speakerOf(author: Author | undefined, self: Author | undefined, users: (login: string) => Author | undefined): Speaker {
  if (author?.kind === "system") return { kind: "watcher", name: "Watcher", self: false };
  if (author?.kind === "supervisor") {
    const owner = author.onBehalfOf || author.login || undefined;
    if (!owner) return { kind: "assistant", name: "Assistant", self: false };
    if (owner === self?.login) return { kind: "assistant", name: "Your assistant", login: owner, self: true };
    const who = (owner === author.login ? author.name : undefined) || users(owner)?.name || owner;
    return { kind: "assistant", name: `${who}'s assistant`, login: owner, self: false };
  }
  if (!author?.login || author.login === self?.login) return { kind: "human", name: "You", login: author?.login ?? self?.login, avatarUrl: author?.avatarUrl ?? self?.avatarUrl, self: true };
  return { kind: "human", name: author.name || users(author.login)?.name || author.login, login: author.login, avatarUrl: author.avatarUrl, self: false };
}

/** Who is viewing and how to name the logins in the transcript, for the author lines. */
const PeopleContext = createContext<{ self?: Author; users: (login: string) => Author | undefined }>({ users: () => undefined });

const avatarBox = "flex size-6 shrink-0 items-center justify-center rounded-full";

export function AgentAvatar() {
  return (
    <span className={cn(avatarBox, "bg-primary text-primary-foreground")} aria-hidden>
      <Bot className="size-3.5" />
    </span>
  );
}

function SpeakerAvatar({ s }: { s: Speaker }) {
  if (s.kind === "watcher")
    return (
      <span className={cn(avatarBox, "bg-muted text-muted-foreground")} aria-hidden>
        <Eye className="size-3.5" />
      </span>
    );
  if (s.kind === "assistant")
    return (
      <span className={cn(avatarBox, "bg-primary/10 text-primary ring-1 ring-primary/30")} aria-hidden>
        <Sparkles className="size-3.5" />
      </span>
    );
  return s.login ? <UserAvatar login={s.login} name={s.name} url={s.avatarUrl} className="size-6" /> : <span className={cn(avatarBox, "bg-muted")} aria-hidden />;
}

/** A stable key for "the same author as the message before", so consecutive messages share one author line. */
function authorKey(m: { role: string; metadata?: { custom?: unknown } }): string {
  if (m.role !== "user") return "agent";
  const a = (m.metadata?.custom as MessageCustom | undefined)?.author;
  return `${a?.kind ?? "user"}:${a?.login ?? ""}:${a?.onBehalfOf ?? ""}`;
}

/** True when the previous message has the same author: the message continues its group without a second author line. */
function useContinued(): boolean {
  return useAuiState((s) => {
    const prev = s.message.index > 0 ? s.thread.messages[s.message.index - 1] : undefined;
    return !!prev && authorKey(prev) === authorKey(s.message);
  });
}

function AuthorLine({ name, tag, at, align }: { name: string; tag?: string; at?: string; align?: "end" }) {
  return (
    <div className={cn("mb-1 flex flex-wrap items-baseline gap-x-1.5 text-xs leading-5", align === "end" && "justify-end")}>
      <span className="font-semibold text-foreground">{name}</span>
      {tag ? <span className="rounded-sm bg-muted px-1 text-[10px] font-medium uppercase tracking-wide text-muted-foreground">{tag}</span> : null}
      {at ? (
        <time dateTime={at} className="text-[11px] text-muted-foreground tabular-nums">
          {format(new Date(at), "HH:mm")}
        </time>
      ) : null}
    </div>
  );
}

const rowPad = (continued: boolean) => (continued ? "pt-0.5 pb-1" : "pt-3 pb-1");

function UserMessage() {
  const custom = useAuiState((s) => s.message.metadata.custom) as MessageCustom | undefined;
  const { self, users } = useContext(PeopleContext);
  const continued = useContinued();
  const s = speakerOf(custom?.author, self, users);
  const tag = custom?.steer ? "steer" : undefined;
  // Your own messages sit on the right; everyone else's (people, assistants, the watcher) on the left with an avatar.
  if (s.self && s.kind === "human")
    return (
      <MessagePrimitive.Root className={cn("flex justify-end px-4", rowPad(continued))} data-speaker="you">
        <div className="max-w-[85%] min-w-0">
          {continued ? null : <AuthorLine name={s.name} tag={tag} at={custom?.createdAt} align="end" />}
          <div className="rounded-2xl rounded-tr-md bg-primary/10 px-3 py-2">
            <MessagePrimitive.Parts components={{ Text: PlainText }} />
          </div>
        </div>
      </MessagePrimitive.Root>
    );
  return (
    <MessagePrimitive.Root className={cn("flex gap-2.5 px-4", rowPad(continued))} data-speaker={s.kind}>
      <div className="w-6 shrink-0">{continued ? null : <SpeakerAvatar s={s} />}</div>
      <div className="max-w-[85%] min-w-0">
        {continued ? null : <AuthorLine name={s.name} tag={tag} at={custom?.createdAt} />}
        <div className={cn("rounded-2xl rounded-tl-md px-3 py-2", s.kind === "assistant" ? "border border-primary/20 bg-primary/5" : "bg-muted")}>
          <MessagePrimitive.Parts components={{ Text: PlainText }} />
        </div>
      </div>
    </MessagePrimitive.Root>
  );
}

function Thinking() {
  const running = useAuiState((s) => s.message.status?.type === "running");
  return running ? (
    <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
      <Loader2 className="size-3 animate-spin" /> Working…
    </span>
  ) : null;
}

function AssistantMessage() {
  const continued = useContinued();
  const at = (useAuiState((s) => s.message.metadata.custom) as MessageCustom | undefined)?.createdAt;
  return (
    <MessagePrimitive.Root className={cn("flex gap-2.5 px-4", rowPad(continued))} data-speaker="agent">
      <div className="w-6 shrink-0">{continued ? null : <AgentAvatar />}</div>
      <div className="min-w-0 flex-1">
        {continued ? null : <AuthorLine name="Agent" at={at} />}
        <MessagePrimitive.Parts components={{ Text: MarkdownText, Reasoning, tools: { Fallback: ToolCard }, ToolGroup, Empty: Thinking, data: { by_name: { memory: ({ data }) => <MemoryNote data={data} />, artifact: ({ data }) => <ArtifactCard pub={data as PublishedItem} /> } } }} />
      </div>
    </MessagePrimitive.Root>
  );
}

/** Unsent composer text per session, kept while the app is open so switching sessions or pages does not lose it. */
const drafts = new Map<string, string>();

function DraftSync({ threadId }: { threadId: string }) {
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);
  // The draft being put back: until the composer shows it, empty text must not erase the stored one.
  const pending = useRef<string | undefined>(undefined);
  useEffect(() => {
    pending.current = drafts.get(threadId);
    if (pending.current) aui.composer().setText(pending.current);
  }, [aui, threadId]);
  useEffect(() => {
    if (pending.current !== undefined) {
      if (text !== pending.current) return;
      pending.current = undefined;
    }
    if (text) drafts.set(threadId, text);
    else drafts.delete(threadId);
  }, [text, threadId]);
  return null;
}

function SlashMenu({ commands }: { commands: Command[] }) {
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);
  if (!text.startsWith("/") || text.includes(" ")) return null;
  const q = text.slice(1).toLowerCase();
  const list = commands.filter((c) => c.name.toLowerCase().startsWith(q)).slice(0, 6);
  if (!list.length) return null;
  return (
    <ul className="mb-2 overflow-hidden rounded-md border bg-popover text-sm shadow-sm" role="listbox" aria-label="Commands">
      {list.map((c) => (
        <li key={c.name}>
          <button type="button" role="option" aria-selected={false} className="flex w-full items-baseline gap-2 px-3 py-1.5 text-left hover:bg-accent" onClick={() => aui.composer().setText(`/${c.name} `)}>
            <code>/{c.name}</code>
            <span className="truncate text-xs text-muted-foreground">{c.argHint ? `${c.argHint} ` : ""}{c.description}</span>
          </button>
        </li>
      ))}
    </ul>
  );
}

function Composer({ running, readOnly, commands, items, chips, onChips }: { running: boolean; readOnly: boolean; commands: Command[]; items: MentionItem[]; chips: MentionItem[]; onChips: (c: MentionItem[]) => void }) {
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);
  const mention = useMention(text, items, chips, onChips, (t) => aui.composer().setText(t));
  return (
    <ComposerPrimitive.Root className="rounded-xl border bg-card p-2 shadow-sm focus-within:ring-2 focus-within:ring-ring/40" onKeyDownCapture={mention.onKeyDownCapture}>
      <SlashMenu commands={commands} />
      <MentionPicker items={mention.list} active={mention.active} onPick={mention.pick} onHover={mention.setIndex} />
      <MentionChips chips={chips} onRemove={(c) => onChips(chips.filter((x) => !(x.kind === c.kind && x.id === c.id)))} />
      <ComposerPrimitive.Attachments>
        {({ attachment }) => (
          <span className="mb-2 mr-2 inline-flex items-center gap-1 rounded-md bg-secondary px-2 py-1 text-xs">
            {attachment.name}
            <AttachmentPrimitive.Remove aria-label={`Remove ${attachment.name}`}>
              <X className="size-3" />
            </AttachmentPrimitive.Remove>
          </span>
        )}
      </ComposerPrimitive.Attachments>
      <ComposerPrimitive.Input
        rows={1}
        maxRows={8}
        placeholder={readOnly ? "You have read-only access" : running ? "Queue a message for when the reply ends…" : "Message the agent (Enter to send, Shift+Enter for a new line)"}
        className="w-full resize-none bg-transparent px-2 py-1.5 text-sm outline-none placeholder:text-muted-foreground disabled:opacity-60"
        aria-label="Message"
      />
      <div className="flex items-center gap-1 pt-1">
        <ComposerPrimitive.AddAttachment asChild>
          <Button type="button" variant="ghost" size="icon" aria-label="Attach an image" className="size-8">
            <Paperclip />
          </Button>
        </ComposerPrimitive.AddAttachment>
        <div className="flex-1" />
        <ComposerPrimitive.Send asChild>
          <Button type="submit" size="sm">
            <Send /> {running ? "Queue" : "Send"}
          </Button>
        </ComposerPrimitive.Send>
      </div>
    </ComposerPrimitive.Root>
  );
}

const dataUrlToAttachment = (name: string, mime: string, url: string): Attachment => ({ name, mime, data: url.slice(url.indexOf(",") + 1) });

/** What the chat tells the page around it: whether a run is going, and what the session amounts to so far. */
export interface ChatStatus {
  running: boolean;
  cancel: () => void;
  title?: string;
  plan?: { id: string; title: string; status: string }[];
  phase?: RunPhase;
  usage?: Usage;
  /** Changed files, the last command and the last run's times, from the transcript (persisted and streaming). */
  outcome?: SessionOutcome;
}

export interface ChatViewProps {
  threadId: string;
  settings: RunSettings;
  readOnly: boolean;
  users: (login: string) => Author | undefined;
  self?: Author;
  suggestions?: string[];
  /** Rendered between the transcript and the composer (e.g. nothing yet). */
  models?: Record<string, ModelInfo>;
  onStatus?: (s: ChatStatus) => void;
  emptyHint?: ReactNode;
  projectId?: string;
  /** The person's assistant thread: its acting tools are confirmed call by call, never "always". */
  assistant?: boolean;
}

export function ChatView({ threadId, settings, readOnly, users, self, suggestions, models, onStatus, emptyHint, projectId, assistant }: ChatViewProps) {
  const chat = useChat(threadId, settings, users, self);
  const commands = useCommands().data ?? [];
  const markSeen = useMarkSeen();
  const mentionItems = useMentionItems(projectId);
  // The roles and skills picked with @ for the next message; the handler reads them through a ref so onNew stays stable.
  const [chips, setChips] = useState<MentionItem[]>([]);
  const chipsRef = useRef(chips);
  chipsRef.current = chips;
  const { messages, running, send, resume, cancel, interrupt, live, busy, thread } = chat;
  const related = useRelatedWork();
  const showRelated = related.show;
  const queue = useQueue(threadId);

  const onNew = useCallback(
    async (m: AppendMessage) => {
      let text = m.content.flatMap((p) => (p.type === "text" ? [p.text] : [])).join("\n").trim();
      const atts: Attachment[] = (m.attachments ?? []).flatMap((a) =>
        a.content.flatMap((c) => (c.type === "image" ? [dataUrlToAttachment(a.name, a.contentType ?? "image/png", c.image)] : [])),
      );
      if (!text && !atts.length) return;
      const cmd = /^\/(\S+)(?:\s+([\s\S]*))?$/.exec(text);
      if (cmd && cmd[1] && commands.some((c) => c.name === cmd[1])) {
        try {
          text = (await api.post<{ prompt: string }>(`/commands/${encodeURIComponent(cmd[1])}/expand`, { args: cmd[2] ?? "" })).prompt;
        } catch {
          toast.error(`Could not expand /${cmd[1]}; sending it as typed.`);
        }
      }
      const picked = chipsRef.current;
      const role = picked.find((c) => c.kind === "role")?.id;
      const skills = picked.filter((c) => c.kind === "skill").map((c) => c.id);
      const deliver = async () => {
        let sent = true;
        await send(text, atts, running ? {} : { role, skills }).catch(() => {
          sent = false;
        });
        if (sent && !running) setChips([]);
      };
      // The first message of a project session starts new work: it is checked like any other (someone may already be on
      // it, it may be done, the team may have decided against it) before it is sent. A failed check does not stop it.
      if (projectId && !running && !readOnly && messages.length === 0 && text) {
        const res = await checkWork({ projectId, kind: "session", title: "", body: text }).catch(() => undefined);
        if (res && blocking(res)) {
          showRelated(res, () => void deliver(), text);
          return;
        }
      }
      await deliver();
    },
    [commands, send, running, projectId, readOnly, messages.length, showRelated],
  );

  const runtime = useExternalStoreRuntime<ChatMessage>({
    messages,
    convertMessage: toThreadMessage,
    isRunning: false,
    isDisabled: readOnly,
    onNew,
    adapters: { attachments: adapter },
  });

  // Recomputed on every streamed delta, but handed up only when it changes, so the page does not re-render per token.
  const outcomeKey = useMemo(() => JSON.stringify(sessionOutcome(messages)), [messages]);
  const outcome = useMemo(() => JSON.parse(outcomeKey) as SessionOutcome, [outcomeKey]);
  useEffect(() => {
    onStatus?.({ running, cancel: () => void cancel(), title: live.title, plan: live.plan, phase: live.phase, usage: live.usage, outcome });
  }, [running, cancel, live.title, live.plan, live.phase, live.usage, outcome, onStatus]);
  const people = useMemo(() => ({ self, users }), [self, users]);

  const t = thread.data;
  useEffect(() => {
    if (t) void markSeen(threadId, t.updatedAt);
  }, [markSeen, threadId, t, messages.length]);

  const usage = useMemo(() => formatUsage(live.usage, settings.model ? models?.[settings.model] : undefined), [live.usage, settings.model, models]);
  const asked = t?.createdBy && interrupt ? t.createdBy : undefined;

  return (
    <PeopleContext.Provider value={people}>
    <MemoryLinkContext.Provider value={projectId}>
    <ArtifactContext.Provider value={threadId}>
    <AssistantRuntimeProvider runtime={runtime}>
      <ThreadPrimitive.Root className="flex h-full min-h-0 flex-col">
        {related.dialog}
        <DraftSync threadId={threadId} />
        <ThreadPrimitive.Viewport className="min-h-0 flex-1 overflow-y-auto scroll-smooth py-2" aria-live="polite">
          <ThreadPrimitive.Empty>
            <div className="mx-auto max-w-md p-8 text-center text-sm text-muted-foreground">{emptyHint ?? "Send a message to start."}</div>
          </ThreadPrimitive.Empty>
          <ThreadPrimitive.Messages components={{ UserMessage, AssistantMessage }} />
        </ThreadPrimitive.Viewport>
        <div className="space-y-2 border-t bg-background px-3 pb-3 pt-2">
          {interrupt ? <InterruptCard interrupt={interrupt} resume={resume} busy={busy} disabled={readOnly} askedUser={asked} assistant={assistant} /> : null}
          {!running && !interrupt && suggestions?.length && messages.length < 3 && !readOnly ? (
            <div className="flex flex-wrap gap-2">
              {suggestions.map((s) => (
                <ThreadPrimitive.Suggestion key={s} prompt={s} send asChild>
                  <Button variant="outline" size="sm" className="rounded-full">
                    {s}
                  </Button>
                </ThreadPrimitive.Suggestion>
              ))}
            </div>
          ) : null}
          <div className="flex items-center justify-between gap-2 px-1 text-xs text-muted-foreground">
            <span>{running ? (live.steps ? `Running · ${plural(live.steps, "step")}` : "Running") : interrupt ? "Waiting for your answer" : live.phase === "failed" ? "Last run failed" : live.phase === "cancelled" ? "Cancelled" : readOnly ? "Read-only" : "Idle"}</span>
            <span className="truncate">{usage}</span>
          </div>
          <QueueCard items={queue.items} running={running} readOnly={readOnly} remove={queue.remove} sendNow={queue.sendNow} discardAll={queue.discardAll} pending={queue.pending} />
          <Composer running={running} readOnly={readOnly} commands={commands} items={mentionItems} chips={chips} onChips={setChips} />
        </div>
      </ThreadPrimitive.Root>
    </AssistantRuntimeProvider>
    </ArtifactContext.Provider>
    </MemoryLinkContext.Provider>
    </PeopleContext.Provider>
  );
}


