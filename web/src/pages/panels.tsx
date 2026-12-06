// Panels of the session view's right-hand side: the changes and files, plan, project memory, activity.
import { formatDistanceToNowStrict } from "date-fns";
import { Activity, AppWindow, CheckCircle2, ChevronRight, Circle, CircleDot, Download, Eye, ExternalLink, File as FileIcon, FileDiff, Folder, FolderOpen, ListTodo, RefreshCw } from "lucide-react";
import { useCallback, useEffect, useState, type Dispatch, type SetStateAction } from "react";
import { NodeApi, Tree, type NodeRendererProps } from "react-arborist";
import { api, downloadFile, authHeaders } from "@/api/client";
import { toastError, useAudit, usePreview } from "@/api/queries";
import type { PlanItem, WorkspaceFile } from "@/api/types";
import { Empty, ListSkeleton } from "@/components/app/common";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { blobToDataUrl, cn } from "@/lib/utils";
import { useElementSize } from "@/lib/hooks";
import type { Changes } from "@/chat/outcome";
import { plural } from "@/chat/outcome";
import { DiffStat, PathLabel } from "@/chat/parts";

interface TreeNode {
  id: string;
  name: string;
  path: string;
  size: number;
  isDir: boolean;
  children?: TreeNode[] | null;
  loaded?: boolean;
}

const toNode = (f: WorkspaceFile): TreeNode => ({ id: f.path, name: f.name, path: f.path, size: f.size, isDir: f.type === "directory", children: f.type === "directory" ? [] : undefined });

function setChildren(nodes: TreeNode[], path: string, kids: TreeNode[]): TreeNode[] {
  return nodes.map((n) => (n.path === path ? { ...n, children: kids, loaded: true } : n.children ? { ...n, children: setChildren(n.children, path, kids) } : n));
}

function Row({ node, style }: NodeRendererProps<TreeNode>) {
  const d = node.data;
  return (
    <div style={style} className={`flex cursor-pointer items-center gap-1.5 rounded px-1 text-sm hover:bg-accent ${node.isSelected ? "bg-accent" : ""}`} onClick={() => (d.isDir ? node.toggle() : node.activate())}>
      {d.isDir ? node.isOpen ? <FolderOpen className="size-4 shrink-0" /> : <Folder className="size-4 shrink-0" /> : <FileIcon className="size-4 shrink-0 text-muted-foreground" />}
      <span className="truncate">{d.name}</span>
      {!d.isDir ? <span className="ml-auto shrink-0 text-xs text-muted-foreground">{d.size < 1024 ? `${d.size} B` : `${Math.ceil(d.size / 1024)} KB`}</span> : null}
    </div>
  );
}

const isImage = (n: string) => /\.(png|jpe?g|gif|webp|svg|bmp)$/i.test(n);

function Preview({ threadId, node, onClose }: { threadId: string; node: TreeNode | null; onClose: () => void }) {
  const [state, setState] = useState<{ text?: string; img?: string; err?: string }>({});
  useEffect(() => {
    setState({});
    if (!node) return;
    let alive = true;
    (async () => {
      try {
        const r = await fetch(`/api/threads/${threadId}/files/download?path=${encodeURIComponent(node.path)}`, { headers: authHeaders() });
        if (!r.ok) throw new Error(`HTTP ${r.status}`);
        if (isImage(node.name)) {
          const url = await blobToDataUrl(await r.blob());
          if (alive) setState({ img: url });
        } else if ((node.size || Number(r.headers.get("Content-Length") ?? 0)) > 300_000) {
          if (alive) setState({ err: "Too large to preview. Download it instead." });
        } else {
          const t = await r.text();
          if (alive) setState(t.includes("\u0000") ? { err: "Binary file. Download it instead." } : { text: t });
        }
      } catch (e) {
        if (alive) setState({ err: e instanceof Error ? e.message : "Failed to load" });
      }
    })();
    return () => {
      alive = false;
    };
  }, [node, threadId]);
  return (
    <Dialog open={!!node} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-3xl">
        <DialogHeader>
          <DialogTitle className="truncate pr-6">{node?.name}</DialogTitle>
          <DialogDescription className="truncate">{node?.path}</DialogDescription>
        </DialogHeader>
        <div className="max-h-[60vh] overflow-auto rounded-md border bg-muted/40 p-2">
          {state.img ? <img src={state.img} alt={node?.name} className="max-w-full" /> : state.err ? <p className="p-2 text-sm text-muted-foreground">{state.err}</p> : state.text !== undefined ? <pre className="whitespace-pre-wrap break-words text-xs">{state.text}</pre> : <ListSkeleton rows={3} />}
        </div>
        <Button variant="outline" className="self-start" onClick={() => node && downloadFile(threadId, node.path, node.name).catch(toastError)}>
          <Download /> Download
        </Button>
      </DialogContent>
    </Dialog>
  );
}

/** The files the agent changed in this session with their +/- line counts; a click opens that file's diff, the eye previews the file as it is now. */
export function ChangesList({ changes, onOpen, onPreview }: { changes: Changes; onOpen?: (path: string) => void; onPreview?: (path: string) => void }) {
  return (
    <section aria-label="Changes" className="p-2">
      <h2 className="flex items-center gap-2 px-1 pb-1.5 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">
        Changes
        <span className="font-normal normal-case tracking-normal">{plural(changes.files.length, "file")}</span>
        <DiffStat added={changes.added} removed={changes.removed} className="ml-auto font-normal normal-case tracking-normal" />
      </h2>
      <ul className="space-y-px">
        {changes.files.map((f) => (
          <li key={f.path} className="flex min-w-0 items-center gap-0.5">
            <button
              type="button"
              onClick={() => onOpen?.(f.path)}
              className="flex min-w-0 flex-1 items-center gap-2 rounded-md px-1.5 py-1 text-left text-xs hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              aria-label={`Open the diff of ${f.path}`}
            >
              <FileDiff className="size-3.5 shrink-0 text-muted-foreground" />
              <PathLabel path={f.path} />
            </button>
            {/* beside the button, not in it: the button's name is its path, and the numbers are not part of that name */}
            {f.edits > 1 ? <span className="shrink-0 text-[11px] text-muted-foreground">{plural(f.edits, "edit")}</span> : null}
            <DiffStat added={f.added} removed={f.removed} className="pl-2 pr-1 text-[11px]" />
            {onPreview ? (
              <button
                type="button"
                onClick={() => onPreview(f.path)}
                className="flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                aria-label={`Preview ${f.path}`}
                title="Preview the file as it is now"
              >
                <Eye className="size-3.5" />
              </button>
            ) : null}
          </li>
        ))}
      </ul>
    </section>
  );
}

/** At most this many top-level entries count as a small workspace: with changes to show, its tree folds away. */
const FEW_FILES = 6;

/**
 * The session's files: what the agent changed first (a click opens the diff), then the workspace tree. A small workspace
 * next to some changes folds its tree behind a toggle, since the changes say more than a short bare listing.
 */
export function FilesPanel({ threadId, refreshKey, changes, onOpenChange }: { threadId: string; refreshKey: unknown; changes?: Changes; onOpenChange?: (path: string) => void }) {
  const hasChanges = !!changes?.files.length;
  const [nodes, setNodes] = useState<TreeNode[] | null>(null);
  const [showTree, setShowTree] = useState(false);
  const [preview, setPreview] = useState<TreeNode | null>(null);
  const load = useCallback(
    async (path: string) => (await api.get<WorkspaceFile[]>(`/threads/${threadId}/files?path=${encodeURIComponent(path)}`)).map(toNode),
    [threadId],
  );
  const [err, setErr] = useState<string>();
  useEffect(() => {
    let alive = true;
    setErr(undefined);
    load("")
      .then((n) => alive && setNodes(n))
      .catch((e: unknown) => alive && setErr(e instanceof Error ? e.message : "Failed to load files"));
    return () => {
      alive = false;
    };
  }, [load, refreshKey]);
  if (!hasChanges) return <WorkspaceTree threadId={threadId} nodes={nodes} setNodes={setNodes} load={load} err={err} />;
  const few = !nodes || nodes.length <= FEW_FILES;
  const treeOpen = !few || showTree;
  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className={cn("shrink-0 overflow-y-auto", treeOpen && "max-h-[45%] border-b")}>
        <ChangesList changes={changes!} onOpen={onOpenChange} onPreview={(p) => setPreview({ id: p, path: p, name: p.split("/").pop() || p, size: 0, isDir: false })} />
      </div>
      <Preview threadId={threadId} node={preview} onClose={() => setPreview(null)} />
      {nodes?.length ? (
        few ? (
          <button type="button" aria-expanded={showTree} onClick={() => setShowTree(!showTree)} className="flex shrink-0 items-center gap-1.5 px-3 py-2 text-left text-[11px] font-semibold uppercase tracking-wide text-muted-foreground hover:text-foreground">
            <ChevronRight className={cn("size-3 transition-transform", showTree && "rotate-90")} />
            Workspace <span className="font-normal normal-case tracking-normal">{plural(nodes.length, "entry", "entries")}</span>
          </button>
        ) : (
          <h3 className="shrink-0 px-3 pt-2 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Workspace</h3>
        )
      ) : null}
      {treeOpen && nodes?.length ? (
        <div className="min-h-0 flex-1">
          <WorkspaceTree threadId={threadId} nodes={nodes} setNodes={setNodes} load={load} err={err} />
        </div>
      ) : null}
    </div>
  );
}

function WorkspaceTree({
  threadId,
  nodes,
  setNodes,
  load,
  err,
}: {
  threadId: string;
  nodes: TreeNode[] | null;
  setNodes: Dispatch<SetStateAction<TreeNode[] | null>>;
  load: (path: string) => Promise<TreeNode[]>;
  err?: string;
}) {
  const [preview, setPreview] = useState<TreeNode | null>(null);
  const [ref, size] = useElementSize<HTMLDivElement>();
  if (err)
    return (
      <Empty icon={<FolderOpen className="size-6 text-muted-foreground/60" />} title="No workspace yet">
        The agent gets a workspace on its first run; the files it reads and writes show up here. ({err})
      </Empty>
    );
  if (!nodes) return <ListSkeleton rows={3} />;
  if (!nodes.length)
    return (
      <Empty icon={<FolderOpen className="size-6 text-muted-foreground/60" />} title="The workspace is empty">
        Files the agent creates or clones appear here, and the ones it changes are listed with their diffs.
      </Empty>
    );
  return (
    <div ref={ref} className="h-full min-h-40 p-2">
      {size.height > 0 ? (
        <Tree<TreeNode>
          data={nodes}
          width={size.width}
          height={size.height}
          rowHeight={28}
          indent={14}
          openByDefault={false}
          disableDrag
          disableEdit
          disableMultiSelection
          childrenAccessor={(d) => d.children ?? null}
          onToggle={(id) => {
            const n = findNode(nodes, id);
            if (n && n.isDir && !n.loaded) void load(n.path).then((kids) => setNodes((cur) => (cur ? setChildren(cur, n.path, kids) : cur))).catch(toastError);
          }}
          onActivate={(node: NodeApi<TreeNode>) => !node.data.isDir && setPreview(node.data)}
        >
          {Row}
        </Tree>
      ) : null}
      <Preview threadId={threadId} node={preview} onClose={() => setPreview(null)} />
    </div>
  );
}

function findNode(nodes: TreeNode[], id: string): TreeNode | undefined {
  for (const n of nodes) {
    if (n.id === id) return n;
    const f = n.children && findNode(n.children, id);
    if (f) return f;
  }
  return undefined;
}

export function PlanPanel({ items }: { items: PlanItem[] }) {
  if (!items.length)
    return (
      <Empty icon={<ListTodo className="size-6 text-muted-foreground/60" />} title="No plan yet">
        For multi-step work the agent keeps a checklist here and ticks it off as it goes. Pick Plan mode in the run settings to have it plan before it changes anything.
      </Empty>
    );
  return (
    <ol className="space-y-2 p-3">
      {items.map((p) => (
        <li key={p.id} className="flex items-start gap-2 text-sm">
          {p.status === "completed" ? <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-success" /> : p.status === "in_progress" ? <CircleDot className="mt-0.5 size-4 shrink-0 text-warning" /> : <Circle className="mt-0.5 size-4 shrink-0 text-muted-foreground" />}
          <span className={p.status === "completed" ? "text-muted-foreground line-through" : undefined}>{p.title}</span>
        </li>
      ))}
    </ol>
  );
}

export function ActivityPanel({ projectId, threadId }: { projectId?: string; threadId: string }) {
  const audit = useAudit(projectId ?? "", 200);
  if (!projectId)
    return (
      <Empty icon={<Activity className="size-6 text-muted-foreground/60" />} title="Personal session">
        Activity (approvals, answers, hand-offs) is recorded for project sessions, where several people can act on the same work.
      </Empty>
    );
  if (audit.isLoading) return <ListSkeleton rows={4} />;
  const rows = (audit.data ?? []).filter((a) => a.threadId === threadId);
  if (!rows.length)
    return (
      <Empty icon={<Activity className="size-6 text-muted-foreground/60" />} title="No activity yet">
        Approvals, answers to the agent's questions and hand-offs in this session are recorded here, with who did them.
      </Empty>
    );
  return (
    <ul className="divide-y">
      {rows.map((a) => (
        <li key={a.id} className="px-3 py-2 text-sm">
          <div>
            <span className="font-medium">{a.actor}</span>
            {a.onBehalfOf ? <span className="text-muted-foreground"> (for {a.onBehalfOf})</span> : null} <span className="text-muted-foreground">{a.action}</span>
          </div>
          <div className="text-xs text-muted-foreground">{formatDistanceToNowStrict(new Date(a.at))} ago</div>
        </li>
      ))}
    </ul>
  );
}

/**
 * The thread's app, running in its sandbox. It is framed without allow-same-origin: the app is code the agent wrote, so it
 * runs in an opaque origin and cannot reach this application's API with the visitor's session.
 */
export function PreviewPanel({ threadId, active }: { threadId: string; active: boolean }) {
  const q = usePreview(threadId, active);
  const [nonce, setNonce] = useState(0);
  const info = q.data;
  if (!info?.running)
    return (
      <Empty icon={<AppWindow className="size-6 text-muted-foreground/60" />} title={q.isLoading ? "Looking for the preview…" : "Nothing is running"}>
        Ask the assistant to preview the app: it starts it in this session's sandbox and it shows up here.
      </Empty>
    );
  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex shrink-0 items-center gap-1 border-b px-2 py-1">
        <span className="truncate text-xs text-muted-foreground">{info.manifest?.run}</span>
        <Button variant="ghost" size="icon" className="ml-auto size-7" title="Reload" onClick={() => setNonce(nonce + 1)}>
          <RefreshCw className="size-4" />
        </Button>
        <Button variant="ghost" size="icon" className="size-7" title="Open in a new tab" asChild>
          <a href={info.url} target="_blank" rel="noreferrer">
            <ExternalLink className="size-4" />
          </a>
        </Button>
      </div>
      <iframe
        key={nonce}
        title="Preview"
        src={info.url}
        className="min-h-0 w-full flex-1 bg-white"
        sandbox="allow-scripts allow-forms allow-popups allow-modals allow-downloads"
      />
    </div>
  );
}
