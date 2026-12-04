import { getCurrentUser, unauthorized } from "@/lib/auth";
import { hasModelKey, MissingModelKeyError } from "@/lib/ai/model-keys";
import { parseGraph } from "@/lib/workflows/graph";
import { runWorkflow } from "@/lib/workflows/runtime";
import { getWorkflow, listRuns } from "@/lib/workflows/store";

export const dynamic = "force-dynamic";

/** Covers the wait in runWorkflow, with room to spare. */
export const maxDuration = 300;

/**
 * Queues a run and waits for the worker to finish it, so "Run now" reports
 * what actually happened. A run that outlasts the wait answers 202 and keeps
 * going; its result lands in run history.
 */
export async function POST(
  request: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const user = await getCurrentUser();
  if (!user) return unauthorized();

  const body = (await request.json().catch(() => ({}))) as Record<string, unknown>;
  const { id } = await params;
  const dryRun = body.dryRun === true;

  // Model steps run on the user's own key. Refusing here beats queueing a run
  // that fails halfway, after its earlier tool steps have already acted.
  if (!dryRun) {
    const workflow = await getWorkflow(user.id, id);
    const parsed = workflow ? parseGraph(workflow.graph) : null;
    const usesModel = parsed?.success && parsed.data.nodes.some((node) => node.kind === "llm");
    if (usesModel && !(await hasModelKey(user.id))) {
      const missing = new MissingModelKeyError();
      return Response.json({ error: missing.message, code: missing.code }, { status: 409 });
    }
  }

  const outcome = await runWorkflow({
    userId: user.id,
    workflowId: id,
    trigger: "MANUAL",
    dryRun,
  });

  // Null means the workflow is missing or owned by somebody else. The same
  // answer for both, so this cannot be used to probe for ids.
  if (!outcome) {
    return Response.json({ error: "Workflow not found." }, { status: 404 });
  }

  if (outcome.kind === "pending") {
    const error =
      outcome.status === "QUEUED"
        ? "The run is queued but no worker has picked it up. Is the workflow worker running?"
        : "The run is still going. Its result will appear in run history.";
    return Response.json(
      { runId: outcome.runId, status: outcome.status, error },
      { status: 202 },
    );
  }

  return Response.json({ run: outcome.summary });
}

/** Recent runs for the run history panel. */
export async function GET(
  request: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const user = await getCurrentUser();
  if (!user) return unauthorized();

  const { id } = await params;
  const runs = await listRuns(user.id, id);

  return Response.json({
    runs: runs.map((run) => ({
      id: run.id,
      status: run.status,
      trigger: run.trigger,
      error: run.error,
      startedAt: run.startedAt?.toISOString() ?? null,
      finishedAt: run.finishedAt?.toISOString() ?? null,
      steps: run.stepRuns.map((step) => ({
        nodeId: step.nodeId,
        status: step.status,
        serverSlug: step.serverSlug,
        toolSlug: step.toolSlug,
        error: step.error,
      })),
    })),
  });
}
