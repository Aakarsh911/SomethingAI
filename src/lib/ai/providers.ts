// What the settings page and the server both need to know about each
// provider. Safe to import from client components: no secrets, no SDKs.

export const MODEL_PROVIDERS = ["OPENAI", "ANTHROPIC", "GOOGLE", "CUSTOM"] as const;
export type ModelProviderId = (typeof MODEL_PROVIDERS)[number];

export type ProviderInfo = {
  id: ModelProviderId;
  label: string;
  /** Pre-selected when the provider's model list includes it. */
  suggestedModel: string | null;
  /** Where to create a key. Null for CUSTOM, which could be anyone. */
  keyUrl: string | null;
  keyPlaceholder: string;
  /** Model steps can look things up on the web. */
  webSearch: boolean;
};

export const PROVIDERS: Record<ModelProviderId, ProviderInfo> = {
  OPENAI: {
    id: "OPENAI",
    label: "OpenAI",
    suggestedModel: "gpt-5.5",
    keyUrl: "https://platform.openai.com/api-keys",
    keyPlaceholder: "sk-...",
    webSearch: true,
  },
  ANTHROPIC: {
    id: "ANTHROPIC",
    label: "Anthropic",
    suggestedModel: "claude-opus-5-5",
    keyUrl: "https://platform.claude.com/settings/keys",
    keyPlaceholder: "sk-ant-...",
    webSearch: true,
  },
  GOOGLE: {
    id: "GOOGLE",
    label: "Google Gemini",
    suggestedModel: null,
    keyUrl: "https://aistudio.google.com/app/apikey",
    keyPlaceholder: "AIza...",
    webSearch: true,
  },
  CUSTOM: {
    id: "CUSTOM",
    label: "Other (OpenAI-compatible)",
    suggestedModel: null,
    keyUrl: null,
    keyPlaceholder: "Your provider's API key",
    webSearch: false,
  },
};

/** Base URLs for well-known OpenAI-compatible providers, offered as shortcuts. */
export const CUSTOM_PRESETS: { label: string; baseUrl: string }[] = [
  { label: "Groq", baseUrl: "https://api.groq.com/openai/v1" },
  { label: "Mistral", baseUrl: "https://api.mistral.ai/v1" },
  { label: "DeepSeek", baseUrl: "https://api.deepseek.com/v1" },
  { label: "xAI", baseUrl: "https://api.x.ai/v1" },
  { label: "OpenRouter", baseUrl: "https://openrouter.ai/api/v1" },
  { label: "Together", baseUrl: "https://api.together.xyz/v1" },
];

export function isModelProvider(value: unknown): value is ModelProviderId {
  return (MODEL_PROVIDERS as readonly unknown[]).includes(value);
}

/** The error code the API answers with when a user has no key yet. */
export const MODEL_KEY_MISSING = "model_key_missing";
