import { getCurrentUser, unauthorized } from "@/lib/auth";
import { toDebugRun } from "@/lib/workflows/run-debug";
import { getRun } from "@/lib/workflows/store";

export const dynamic = "force-dynamic";

/** One run with every step's input, output, error and calls; polled while it runs. */
export async function GET(
  _request: Request,
  { params }: { params: Promise<{ id: string; runId: string }> },
) {
  const user = await getCurrentUser();
  if (!user) return unauthorized();

  const { id, runId } = await params;
  const run = await getRun(user.id, runId);
  if (!run || run.workflowId !== id) {
    return Response.json({ error: "Run not found." }, { status: 404 });
  }

  return Response.json({ run: toDebugRun(run) });
}
