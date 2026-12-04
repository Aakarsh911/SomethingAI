import "server-only";
import { decrypt, encrypt } from "@/lib/crypto";
import { prisma } from "@/lib/db";
import type { ModelConfig } from "./model-client";
import { MODEL_KEY_MISSING, PROVIDERS, type ModelProviderId } from "./providers";

/** What the settings page may see: everything except the key itself. */
export type ModelKeySummary = {
  provider: ModelProviderId;
  providerLabel: string;
  model: string;
  baseUrl: string | null;
  keyHint: string;
  updatedAt: string;
};

export class MissingModelKeyError extends Error {
  readonly code = MODEL_KEY_MISSING;
  constructor() {
    super(
      "Add your AI provider key under Settings → AI model first. Workflows run on your own key.",
    );
  }
}

/** `sk-proj-abc...wxyz` → `…wxyz`. Short keys show nothing. */
export function hintFor(apiKey: string): string {
  return apiKey.length >= 12 ? `…${apiKey.slice(-4)}` : "…";
}

export async function getModelKeySummary(userId: string): Promise<ModelKeySummary | null> {
  const row = await prisma.userModelKey.findUnique({ where: { userId } });
  if (!row) return null;
  return {
    provider: row.provider,
    providerLabel: PROVIDERS[row.provider].label,
    model: row.model,
    baseUrl: row.baseUrl,
    keyHint: row.keyHint,
    updatedAt: row.updatedAt.toISOString(),
  };
}

export async function hasModelKey(userId: string): Promise<boolean> {
  return (await prisma.userModelKey.count({ where: { userId } })) > 0;
}

/** The decrypted config, or null when the user has not added a key. */
export async function getModelConfig(userId: string): Promise<ModelConfig | null> {
  const row = await prisma.userModelKey.findUnique({ where: { userId } });
  if (!row) return null;
  return {
    provider: row.provider,
    model: row.model,
    baseUrl: row.baseUrl,
    apiKey: decrypt(row.apiKey),
  };
}

export async function requireModelConfig(userId: string): Promise<ModelConfig> {
  const config = await getModelConfig(userId);
  if (!config) throw new MissingModelKeyError();
  return config;
}

/** Callers validate the key (listModels) and the base URL before saving. */
export async function saveModelKey(userId: string, config: ModelConfig): Promise<void> {
  const data = {
    provider: config.provider,
    model: config.model,
    baseUrl: config.provider === "CUSTOM" ? config.baseUrl : null,
    apiKey: encrypt(config.apiKey),
    keyHint: hintFor(config.apiKey),
  };
  await prisma.userModelKey.upsert({
    where: { userId },
    create: { userId, ...data },
    update: data,
  });
}

export async function deleteModelKey(userId: string): Promise<void> {
  await prisma.userModelKey.deleteMany({ where: { userId } });
}
