import "server-only";
import { checkCustomBaseUrl, EndpointError } from "./endpoint";
import { getModelConfig } from "./model-keys";
import type { ModelConfig } from "./model-client";
import { isModelProvider } from "./providers";

export class ModelKeyInputError extends Error {}

/**
 * Reads { provider, apiKey?, baseUrl? } from a settings request.
 *
 * A blank apiKey means "keep the one I saved", so a user can switch models
 * without pasting the key again — allowed only while the provider and base
 * URL are unchanged, or the saved key would be sent to a different company.
 */
export async function readKeyInput(
  userId: string,
  body: Record<string, unknown> | null,
): Promise<Omit<ModelConfig, "model">> {
  const provider = body?.provider;
  if (!isModelProvider(provider)) {
    throw new ModelKeyInputError("Pick a provider.");
  }

  let baseUrl: string | null = null;
  if (provider === "CUSTOM") {
    const raw = typeof body?.baseUrl === "string" ? body.baseUrl : "";
    if (!raw.trim()) throw new ModelKeyInputError("Enter the provider's base URL.");
    try {
      baseUrl = await checkCustomBaseUrl(raw);
    } catch (error) {
      throw new ModelKeyInputError(
        error instanceof EndpointError ? error.message : "The base URL is not usable.",
      );
    }
  }

  let apiKey = typeof body?.apiKey === "string" ? body.apiKey.trim() : "";
  if (!apiKey) {
    const saved = await getModelConfig(userId);
    if (!saved || saved.provider !== provider || saved.baseUrl !== baseUrl) {
      throw new ModelKeyInputError("Paste your API key.");
    }
    apiKey = saved.apiKey;
  }
  if (apiKey.length > 1000 || /\s/.test(apiKey)) {
    throw new ModelKeyInputError("That does not look like an API key.");
  }

  return { provider, apiKey, baseUrl };
}
