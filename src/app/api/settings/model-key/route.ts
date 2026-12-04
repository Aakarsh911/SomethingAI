import { getCurrentUser, unauthorized } from "@/lib/auth";
import { listModels, ModelProviderError } from "@/lib/ai/model-client";
import { ModelKeyInputError, readKeyInput } from "@/lib/ai/model-key-input";
import {
  deleteModelKey,
  getModelKeySummary,
  saveModelKey,
} from "@/lib/ai/model-keys";

export const dynamic = "force-dynamic";

/** The saved provider and model, never the key. */
export async function GET() {
  const user = await getCurrentUser();
  if (!user) return unauthorized();
  return Response.json({ key: await getModelKeySummary(user.id) });
}

/** Saves a key after checking it works and can use the chosen model. */
export async function PUT(request: Request) {
  const user = await getCurrentUser();
  if (!user) return unauthorized();

  const body = (await request.json().catch(() => null)) as Record<string, unknown> | null;
  const model = typeof body?.model === "string" ? body.model.trim() : "";

  try {
    if (!model || model.length > 200) {
      throw new ModelKeyInputError("Pick a model.");
    }
    const input = await readKeyInput(user.id, body);

    // Saving an unchecked key would only move the failure to the first run.
    const models = await listModels(input);
    if (models.length > 0 && !models.includes(model)) {
      throw new ModelKeyInputError(`${model} is not available with this key.`);
    }

    await saveModelKey(user.id, { ...input, model });
  } catch (error) {
    if (error instanceof ModelKeyInputError || error instanceof ModelProviderError) {
      return Response.json({ error: error.message }, { status: 400 });
    }
    throw error;
  }

  return Response.json({ key: await getModelKeySummary(user.id) });
}

export async function DELETE() {
  const user = await getCurrentUser();
  if (!user) return unauthorized();
  await deleteModelKey(user.id);
  return Response.json({ ok: true });
}
