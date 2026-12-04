import { getCurrentUser, unauthorized } from "@/lib/auth";
import { listModels, ModelProviderError } from "@/lib/ai/model-client";
import { ModelKeyInputError, readKeyInput } from "@/lib/ai/model-key-input";
import { PROVIDERS } from "@/lib/ai/providers";

export const dynamic = "force-dynamic";

/**
 * "Test key": checks the key against the provider and returns the models it
 * can use, for the model picker. Nothing is saved.
 */
export async function POST(request: Request) {
  const user = await getCurrentUser();
  if (!user) return unauthorized();

  const body = (await request.json().catch(() => null)) as Record<string, unknown> | null;

  try {
    const input = await readKeyInput(user.id, body);
    const models = await listModels(input);
    const suggested = PROVIDERS[input.provider].suggestedModel;
    return Response.json({
      models,
      suggested: suggested && models.includes(suggested) ? suggested : (models[0] ?? null),
    });
  } catch (error) {
    if (error instanceof ModelKeyInputError || error instanceof ModelProviderError) {
      return Response.json({ error: error.message }, { status: 400 });
    }
    throw error;
  }
}
