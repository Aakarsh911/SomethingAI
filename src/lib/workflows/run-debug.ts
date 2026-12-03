import type { RunStatus, WorkflowTrigger } from "@/generated/prisma/enums";
import type { getRun } from "@/lib/workflows/store";

/** One tool or model call inside a step, as the worker traced it. */
export type DebugCall = {
  kind: "tool" | "model" | "repair";
  item?: number;
  tool?: string;
  input?: unknown;
  output?: unknown;
  error?: string;
  startedAt: string;
  finishedAt?: string;
};

export type DebugStep = {
  nodeId: string;
  label: string;
  kind: string;
  status: RunStatus;
  serverSlug: string | null;
  toolSlug: string | null;
  input: string | null;
  output: string | null;
  error: string | null;
  calls: DebugCall[];
  startedAt: string | null;
  finishedAt: string | null;
};

export type DebugRun = {
  id: string;
  status: RunStatus;
  trigger: WorkflowTrigger;
  dryRun: boolean;
  error: string | null;
  output: string | null;
  createdAt: string;
  startedAt: string | null;
  finishedAt: string | null;
  steps: DebugStep[];
  /** Steps of the run's graph that never started, in graph order. */
  notReached: { nodeId: string; label: string }[];
};

/** Big enough to read a sheet's rows, small enough to poll every second. */
const FIELD_LIMIT = 50_000;

function text(value: unknown): string | null {
  if (value === null || value === undefined) return null;
  const shown = typeof value === "string" ? value : JSON.stringify(value, null, 2);
  if (!shown.trim()) return null;
  return shown.length > FIELD_LIMIT
    ? `${shown.slice(0, FIELD_LIMIT)}\n…(truncated, ${shown.length} characters in all)`
    : shown;
}

type SnapshotNode = { id: string; kind: string; label?: string; toolSlug?: string };

/** Reads node names from the run's graph snapshot, which may predate the current schema. */
function snapshotNodes(snapshot: unknown): SnapshotNode[] {
  const nodes = (snapshot as { nodes?: unknown } | null)?.nodes;
  if (!Array.isArray(nodes)) return [];
  return nodes.filter(
    (node): node is SnapshotNode =>
      typeof node === "object" && node !== null && typeof node.id === "string",
  );
}

function nodeLabel(node: SnapshotNode | undefined, fallback: string): string {
  return node?.label?.trim() || node?.toolSlug || fallback;
}

export function toDebugRun(run: NonNullable<Awaited<ReturnType<typeof getRun>>>): DebugRun {
  const nodes = snapshotNodes(run.graphSnapshot);
  const byId = new Map(nodes.map((node) => [node.id, node]));
  const started = new Set(run.stepRuns.map((step) => step.nodeId));

  return {
    id: run.id,
    status: run.status,
    trigger: run.trigger,
    dryRun: run.dryRun,
    error: run.error,
    output: text(run.output),
    createdAt: run.createdAt.toISOString(),
    startedAt: run.startedAt?.toISOString() ?? null,
    finishedAt: run.finishedAt?.toISOString() ?? null,
    steps: run.stepRuns.map((step) => {
      const node = byId.get(step.nodeId);
      return {
        nodeId: step.nodeId,
        label: nodeLabel(node, step.nodeId),
        kind: node?.kind ?? (step.toolSlug ? "tool" : "llm"),
        status: step.status,
        serverSlug: step.serverSlug,
        toolSlug: step.toolSlug,
        input: text(step.input),
        output: text(step.output),
        error: step.error,
        calls: Array.isArray(step.trace) ? (step.trace as DebugCall[]) : [],
        startedAt: step.startedAt?.toISOString() ?? null,
        finishedAt: step.finishedAt?.toISOString() ?? null,
      };
    }),
    notReached: nodes
      .filter((node) => node.kind !== "trigger" && !started.has(node.id))
      .map((node) => ({ nodeId: node.id, label: nodeLabel(node, node.id) })),
  };
}
