import { getCurrentUser, unauthorized } from "@/lib/auth";
import { getModelConfig, MissingModelKeyError } from "@/lib/ai/model-keys";
import {
  availableToolsForUser,
  connectableCatalogForUser,
  connectedAccountsForUser,
} from "@/lib/ai/tool-catalog";
import { hydrateNeededConnections } from "@/lib/mcp/needed";
import {
  GenerationError,
  generateWorkflowDraft,
  type BuilderMessage,
} from "@/lib/ai/generate-workflow";
import { parseGraph, type WorkflowGraph } from "@/lib/workflows/graph";
import {
  isUserTrigger,
  isValidTimezone,
  ScheduleError,
  scheduleView,
} from "@/lib/workflows/schedule";
import {
  getWorkflow,
  listVersions,
  updateWorkflow,
  versionView,
} from "@/lib/workflows/store";

export const dynamic = "force-dynamic";

export async function POST(
  request: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const user = await getCurrentUser();
  if (!user) return unauthorized();

  let body: Record<string, unknown>;
  try {
    body = (await request.json()) as Record<string, unknown>;
  } catch {
    return Response.json({ error: "Expected a JSON body." }, { status: 400 });
  }

  const messages = readMessages(body.messages);
  if (!messages) {
    return Response.json(
      { error: "Describe how you want to change this workflow." },
      { status: 400 },
    );
  }
  if (
    messages.length > 20 ||
    messages.some((message) => message.content.length > 2000)
  ) {
    return Response.json(
      { error: "That edit conversation is too long." },
      { status: 400 },
    );
  }

  const { id } = await params;
  const workflow = await getWorkflow(user.id, id);
  if (!workflow) {
    return Response.json({ error: "Workflow not found." }, { status: 404 });
  }

  const parsed = parseGraph(workflow.graph);
  if (!parsed.success) {
    return Response.json(
      { error: "The stored workflow graph is invalid." },
      { status: 422 },
    );
  }
  if (!isEditableGraph(parsed.data)) {
    return Response.json(
      {
        error:
          "Text editing does not support condition branches, steps that merge, or disconnected nodes yet.",
      },
      { status: 422 },
    );
  }
  const claimed =
    typeof body.timezone === "string" ? body.timezone.trim() : "";
  const timezone = isValidTimezone(claimed) ? claimed : "UTC";
  // Generation runs on the user's own provider key; there is no shared one.
  const model = await getModelConfig(user.id);
  if (!model) {
    const missing = new MissingModelKeyError();
    return Response.json({ error: missing.message, code: missing.code }, { status: 409 });
  }

  const [tools, accounts, connectable] = await Promise.all([
    availableToolsForUser(user.id),
    connectedAccountsForUser(user.id),
    connectableCatalogForUser(user.id),
  ]);

  try {
    const result = await generateWorkflowDraft({
      messages,
      tools,
      connectable,
      timezone,
      identity: { email: user.email, accounts },
      model,
      existing: {
        name: workflow.name,
        description: workflow.description,
        graph: parsed.data,
        trigger: isUserTrigger(workflow.trigger) ? workflow.trigger : "MANUAL",
        cron: workflow.cron,
        timezone: workflow.timezone,
        runAt: workflow.runAt?.toISOString() ?? null,
      },
    });

    if (result.kind === "questions") {
      return Response.json({ questions: result.questions });
    }
    if (result.kind === "connect") {
      const connections = await hydrateNeededConnections(user.id, result.needs);
      if (connections.length > 0) {
        return Response.json({ connections });
      }
      return Response.json(
        {
          error:
            "This change needs an integration that is not in the catalog yet.",
        },
        { status: 422 },
      );
    }

    const latestInstruction =
      messages.find((message) => message.role === "user")?.content ??
      "Updated with AI";
    // The model cannot write ONCE, and often forgets WEBHOOK, so MANUAL here
    // means "leave when it runs alone". Writing it back would cancel either.
    const keepSchedule =
      (workflow.trigger === "ONCE" || workflow.trigger === "WEBHOOK") &&
      result.draft.trigger === "MANUAL";
    const updated = await updateWorkflow(user.id, workflow.id, {
      name: result.draft.name.slice(0, 120),
      description: result.draft.description.slice(0, 2000),
      graph: result.draft.graph,
      ...(keepSchedule
        ? {}
        : {
            trigger: result.draft.trigger,
            cron: result.draft.cron,
            timezone: result.draft.timezone,
          }),
      versionNote: `AI edit: ${latestInstruction.slice(0, 100)}`,
    });
    if (!updated) {
      return Response.json({ error: "Workflow not found." }, { status: 404 });
    }

    const versions = await listVersions(user.id, workflow.id);
    return Response.json({
      workflow: {
        id: updated.id,
        name: updated.name,
        description: updated.description,
        trigger: updated.trigger,
        cron: updated.cron,
        timezone: updated.timezone,
        schedule: scheduleView(updated),
        graph: updated.graph,
        updatedAt: updated.updatedAt.toISOString(),
      },
      versions: versions.map(versionView),
      droppedArgs: result.draft.droppedArgs,
    });
  } catch (error) {
    if (error instanceof GenerationError || error instanceof ScheduleError) {
      return Response.json({ error: error.message }, { status: 422 });
    }
    console.error("workflow modification failed", error);
    return Response.json(
      { error: "Could not change the workflow just now. Try again." },
      { status: 502 },
    );
  }
}

function readMessages(value: unknown): BuilderMessage[] | null {
  if (!Array.isArray(value)) return null;

  const messages = value
    .filter(
      (entry): entry is { role: unknown; content: unknown } =>
        typeof entry === "object" && entry !== null,
    )
    .map((entry) => ({
      role:
        entry.role === "assistant"
          ? ("assistant" as const)
          : ("user" as const),
      content:
        typeof entry.content === "string" ? entry.content.trim() : "",
    }))
    .filter((message) => message.content.length > 0);

  return messages.length > 0 ? messages : null;
}

/**
 * Whether the generator can rewrite this graph without losing anything: a
 * tree of tool and llm steps under the trigger. Paths may split, but every
 * step has one parent, since a plan step names exactly one step it follows.
 * Branch nodes are out because a plan cannot express them.
 */
function isEditableGraph(graph: WorkflowGraph): boolean {
  const trigger = graph.nodes.find((node) => node.kind === "trigger");
  if (!trigger) return false;
  if (graph.nodes.some((node) => node.kind === "branch")) return false;
  if (graph.edges.length !== graph.nodes.length - 1) return false;

  const outgoing = new Map<string, string[]>();
  const incoming = new Map<string, number>();
  for (const edge of graph.edges) {
    outgoing.set(edge.from, [...(outgoing.get(edge.from) ?? []), edge.to]);
    incoming.set(edge.to, (incoming.get(edge.to) ?? 0) + 1);
  }
  if ((incoming.get(trigger.id) ?? 0) !== 0) return false;
  if (
    graph.nodes.some(
      (node) => node.id !== trigger.id && (incoming.get(node.id) ?? 0) !== 1,
    )
  ) {
    return false;
  }

  // One parent each and n - 1 edges still allows a cycle cut off from the
  // trigger, so check that everything is actually reachable.
  const visited = new Set<string>();
  const pending = [trigger.id];
  while (pending.length > 0) {
    const id = pending.pop()!;
    if (visited.has(id)) continue;
    visited.add(id);
    pending.push(...(outgoing.get(id) ?? []));
  }
  return visited.size === graph.nodes.length;
}
