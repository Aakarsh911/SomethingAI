import "server-only";
import Anthropic from "@anthropic-ai/sdk";
import { betaZodOutputFormat } from "@anthropic-ai/sdk/helpers/beta/zod";
import OpenAI from "openai";
import { zodTextFormat } from "openai/helpers/zod";
import { z } from "zod";
import { PROVIDERS, type ModelProviderId } from "./providers";

/**
 * Everything needed to call one user's model. `apiKey` is decrypted; never
 * send this object to the browser.
 */
export type ModelConfig = {
  provider: ModelProviderId;
  model: string;
  /** Checked by checkCustomBaseUrl. Only set for CUSTOM. */
  baseUrl: string | null;
  apiKey: string;
};

export type ChatMessage = { role: "user" | "assistant"; content: string };

/** A provider failure, worded so the user can act on it. */
export class ModelProviderError extends Error {}

const GOOGLE_BASE = "https://generativelanguage.googleapis.com/v1beta";

/** Generous for a workflow plan; well under what any current model allows. */
const MAX_OUTPUT_TOKENS = 16000;

/** Rejects slow providers before the route's own time limit does. */
const TIMEOUT_MS = 120_000;

// Opted into server-side refusal fallbacks: on a policy decline the API
// re-runs the request on a fallback model instead of returning nothing.
// "default" is only accepted on these models.
const ANTHROPIC_FALLBACK_MODELS = new Set([
  "claude-fable-5-2",
  "claude-fable-5-1",
  "claude-opus-5-5",
  "claude-opus-5",
  "claude-sonnet-5-5",
]);

function label(provider: ModelProviderId) {
  return provider === "CUSTOM" ? "Your provider" : PROVIDERS[provider].label;
}

/** One wording per failure kind, whichever provider produced it. */
function errorForStatus(
  provider: ModelProviderId,
  status: number | undefined,
  detail: string,
): ModelProviderError {
  const name = label(provider);
  if (status === 401 || status === 403) {
    return new ModelProviderError(
      `${name} refused your API key. Check it under Settings → AI model.`,
    );
  }
  if (status === 402 || /quota|credit|billing|insufficient/i.test(detail)) {
    return new ModelProviderError(
      `${provider === "CUSTOM" ? "Your provider account" : `Your ${name} account`} is out of credits or over its quota. Add credits and try again.`,
    );
  }
  if (status === 429) {
    return new ModelProviderError(
      `${name} is rate-limiting your key right now. Wait a moment and try again.`,
    );
  }
  if (status === 404) {
    return new ModelProviderError(
      `${name} does not recognise that model for your key. Pick another one under Settings → AI model.`,
    );
  }
  if (status === 500 || status === 502 || status === 503 || status === 529) {
    return new ModelProviderError(
      `${name} is overloaded right now. Wait a minute and try again.`,
    );
  }
  return new ModelProviderError(
    `${name} returned an error${status ? ` (${status})` : ""}: ${detail.slice(0, 300)}`,
  );
}

function mapError(provider: ModelProviderId, error: unknown): Error {
  if (error instanceof ModelProviderError) return error;
  if (error instanceof OpenAI.APIError) {
    return errorForStatus(provider, error.status, `${error.code ?? ""} ${error.message}`);
  }
  if (error instanceof Anthropic.APIError) {
    return errorForStatus(provider, error.status, error.message);
  }
  if (error instanceof Error && (error.name === "TimeoutError" || error.name === "AbortError")) {
    return new ModelProviderError(`${label(provider)} took too long to answer.`);
  }
  if (error instanceof TypeError) {
    // fetch() network failures surface as TypeError.
    return new ModelProviderError(`Could not reach ${label(provider)}: ${error.message}`);
  }
  return error instanceof Error ? error : new Error("Unknown provider error.");
}

/* ------------------------------------------------------------------ Google */

async function googleFetch(apiKey: string, path: string, init?: RequestInit) {
  const response = await fetch(`${GOOGLE_BASE}${path}`, {
    ...init,
    headers: {
      "Content-Type": "application/json",
      "x-goog-api-key": apiKey,
      ...init?.headers,
    },
    signal: AbortSignal.timeout(TIMEOUT_MS),
  });
  const body: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    // A refused key comes back wrapped in a one-element array.
    const envelope = (Array.isArray(body) ? body[0] : body) as
      | { error?: { message?: string } }
      | null;
    const detail = envelope?.error?.message ?? response.statusText;
    // Google answers a bad key with 400 API_KEY_INVALID rather than 401.
    const status = /API key not valid|API_KEY_INVALID/i.test(detail) ? 401 : response.status;
    throw errorForStatus("GOOGLE", status, detail);
  }
  return body;
}

// Gemini's list includes speech, image and embedding models that cannot run
// a text step.
const GOOGLE_NON_TEXT = /tts|image|embedding|aqa|live|audio|native-audio|veo|imagen/i;

/* ------------------------------------------------------------- list models */

function openAiClient(config: Pick<ModelConfig, "provider" | "apiKey" | "baseUrl">) {
  return new OpenAI({
    apiKey: config.apiKey,
    baseURL: config.provider === "CUSTOM" ? (config.baseUrl ?? undefined) : undefined,
    timeout: TIMEOUT_MS,
    maxRetries: 1,
  });
}

// OpenAI's list includes embeddings, audio and image models that cannot run a
// text step. Dropping them keeps the picker short.
const OPENAI_NON_TEXT =
  /embedding|whisper|tts|dall-e|davinci|babbage|moderation|image|audio|realtime|transcribe|search|computer-use|codex|sora/i;

/**
 * Lists the models the key can use. Doubles as the key check: a refused key
 * throws ModelProviderError.
 */
export async function listModels(
  config: Pick<ModelConfig, "provider" | "apiKey" | "baseUrl">,
): Promise<string[]> {
  try {
    switch (config.provider) {
      case "OPENAI": {
        const ids: string[] = [];
        for await (const model of openAiClient(config).models.list()) {
          if (!OPENAI_NON_TEXT.test(model.id)) ids.push(model.id);
        }
        return ids.sort().reverse();
      }
      case "CUSTOM": {
        const ids: string[] = [];
        for await (const model of openAiClient(config).models.list()) ids.push(model.id);
        return ids.sort();
      }
      case "ANTHROPIC": {
        const client = new Anthropic({ apiKey: config.apiKey, timeout: TIMEOUT_MS, maxRetries: 1 });
        const ids: string[] = [];
        // Newest first, which is the order the API returns.
        for await (const model of client.models.list()) ids.push(model.id);
        return ids;
      }
      case "GOOGLE": {
        const ids: string[] = [];
        let pageToken: string | undefined;
        do {
          const query = new URLSearchParams({ pageSize: "1000" });
          if (pageToken) query.set("pageToken", pageToken);
          const page = (await googleFetch(config.apiKey, `/models?${query}`)) as {
            models?: { name: string; supportedGenerationMethods?: string[] }[];
            nextPageToken?: string;
          };
          for (const model of page.models ?? []) {
            if (
              model.supportedGenerationMethods?.includes("generateContent") &&
              !GOOGLE_NON_TEXT.test(model.name)
            ) {
              ids.push(model.name.replace(/^models\//, ""));
            }
          }
          pageToken = page.nextPageToken;
        } while (pageToken);
        return ids.sort().reverse();
      }
    }
  } catch (error) {
    throw mapError(config.provider, error);
  }
}

/* ----------------------------------------------------- structured generation */

/**
 * Asks the user's model for one JSON object matching `schema`.
 *
 * Each provider gets its own way of enforcing the shape — OpenAI and
 * Anthropic structured outputs, Gemini's response schema, plain JSON mode for
 * compatible endpoints — and the result is validated against `schema` here
 * regardless, because only some of those are guarantees. Returns null when
 * the model produced nothing usable.
 */
export async function generateStructured<Schema extends z.ZodObject>(input: {
  config: ModelConfig;
  system: string;
  messages: ChatMessage[];
  schema: Schema;
  /** Short snake_case name for the output format. */
  name: string;
}): Promise<z.infer<Schema> | null> {
  const { config, system, messages, schema, name } = input;
  try {
    switch (config.provider) {
      case "OPENAI": {
        const response = await openAiClient(config).responses.parse({
          model: config.model,
          input: [{ role: "system", content: system }, ...messages],
          text: { format: zodTextFormat(schema, name) },
        });
        // The helper types its result loosely for a generic schema.
        return response.output_parsed as z.infer<Schema> | null;
      }

      case "ANTHROPIC": {
        const client = new Anthropic({ apiKey: config.apiKey, timeout: TIMEOUT_MS, maxRetries: 1 });
        const fallback = ANTHROPIC_FALLBACK_MODELS.has(config.model);
        const response = await client.beta.messages.parse({
          model: config.model,
          max_tokens: MAX_OUTPUT_TOKENS,
          system,
          messages,
          output_config: { format: betaZodOutputFormat(schema) },
          ...(fallback
            ? { betas: ["server-side-fallback-2026-07-01"], fallbacks: "default" as const }
            : {}),
        });
        if (response.stop_reason === "refusal") {
          throw new ModelProviderError(
            "Anthropic's model declined this request. Try rewording it.",
          );
        }
        if (response.stop_reason === "max_tokens") {
          throw new ModelProviderError(
            "The model ran out of room before finishing the plan. Try a smaller request.",
          );
        }
        return response.parsed_output ?? null;
      }

      case "GOOGLE": {
        // The Interactions API, not generateContent: Google closed that to
        // keys created after late 2026. Stateless (store: false), so the
        // whole conversation goes in every request.
        const body = (await googleFetch(config.apiKey, "/interactions", {
          method: "POST",
          body: JSON.stringify({
            model: config.model,
            store: false,
            system_instruction: system,
            input: messages.map((message) => ({
              type: message.role === "assistant" ? "model_output" : "user_input",
              content: [{ type: "text", text: message.content }],
            })),
            response_format: {
              type: "text",
              mime_type: "application/json",
              schema: jsonSchemaOf(schema),
            },
            generation_config: { max_output_tokens: MAX_OUTPUT_TOKENS },
          }),
        })) as {
          status?: string;
          steps?: { type: string; content?: { type: string; text?: string }[] }[];
          errors?: { code?: string; message?: string }[];
        };
        if (body.status === "incomplete") {
          throw new ModelProviderError(
            "The model ran out of room before finishing the plan. Try a smaller request.",
          );
        }
        if (body.status === "failed" || body.status === "cancelled") {
          const reason = body.errors?.[0]?.message ?? body.errors?.[0]?.code ?? body.status;
          throw new ModelProviderError(`Gemini did not finish this request (${reason}).`);
        }
        const text = (body.steps ?? [])
          .filter((step) => step.type === "model_output")
          .flatMap((step) => step.content ?? [])
          .map((part) => (part.type === "text" ? (part.text ?? "") : ""))
          .join("");
        return parseJson(schema, text);
      }

      case "CUSTOM": {
        // JSON mode is the one structured-output feature nearly every
        // compatible provider implements, so the schema goes in the prompt.
        const response = await openAiClient(config).chat.completions.create({
          model: config.model,
          response_format: { type: "json_object" },
          messages: [
            {
              role: "system",
              content: `${system}\n\nReply with one JSON object and nothing else. It must match this JSON Schema exactly:\n${JSON.stringify(jsonSchemaOf(schema))}`,
            },
            ...messages,
          ],
        });
        return parseJson(schema, response.choices[0]?.message?.content ?? "");
      }
    }
  } catch (error) {
    throw mapError(config.provider, error);
  }
}

/** JSON Schema for providers that take one directly, minus the `$schema` tag. */
function jsonSchemaOf(schema: z.ZodObject): Record<string, unknown> {
  const json = z.toJSONSchema(schema) as Record<string, unknown>;
  delete json.$schema;
  return json;
}

function parseJson<Schema extends z.ZodObject>(
  schema: Schema,
  text: string,
): z.infer<Schema> | null {
  // Some models wrap JSON in a markdown fence despite being told not to.
  const unfenced = text.trim().replace(/^```(?:json)?\s*|\s*```$/g, "");
  let raw: unknown;
  try {
    raw = JSON.parse(unfenced);
  } catch {
    return null;
  }
  const result = schema.safeParse(raw);
  if (!result.success) {
    throw new ModelProviderError(
      `The model's reply did not match the workflow format (${result.error.issues
        .slice(0, 3)
        .map((issue) => `${issue.path.join(".")}: ${issue.message}`)
        .join("; ")}). A stronger model usually fixes this.`,
    );
  }
  return result.data;
}
