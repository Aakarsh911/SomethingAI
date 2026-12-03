import { getCurrentUser, unauthorized } from "@/lib/auth";
import { listRunHeaders } from "@/lib/workflows/store";

export const dynamic = "force-dynamic";

/** Recent runs, without steps, for the debug panel's run picker. */
export async function GET(
  _request: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const user = await getCurrentUser();
  if (!user) return unauthorized();

  const { id } = await params;
  const runs = await listRunHeaders(user.id, id);

  return Response.json({
    runs: runs.map((run) => ({
      id: run.id,
      status: run.status,
      trigger: run.trigger,
      dryRun: run.dryRun,
      createdAt: run.createdAt.toISOString(),
    })),
  });
}
