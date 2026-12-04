"use client";

import { useRouter } from "next/navigation";
import { useState, useTransition } from "react";
import { ArrowUpRight, Check, KeyRound } from "lucide-react";
import type { ModelKeySummary } from "@/lib/ai/model-keys";
import {
  CUSTOM_PRESETS,
  MODEL_PROVIDERS,
  PROVIDERS,
  type ModelProviderId,
} from "@/lib/ai/providers";
import { cn } from "@/lib/utils";

const primaryButton =
  "inline-flex h-9 cursor-pointer items-center justify-center gap-1.5 rounded-lg bg-primary px-4 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/85 disabled:cursor-not-allowed disabled:opacity-50";

const secondaryButton =
  "inline-flex h-9 cursor-pointer items-center justify-center rounded-lg border border-border bg-card px-4 text-sm font-medium text-foreground shadow-sm transition hover:bg-accent disabled:cursor-not-allowed disabled:opacity-50";

const field =
  "h-10 w-full rounded-xl border border-input bg-card px-3 text-sm text-foreground shadow-sm outline-none placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50";

type Busy = "check" | "save" | "remove" | null;

export function ModelKeyForm({ saved }: { saved: ModelKeySummary | null }) {
  const router = useRouter();
  const [, startTransition] = useTransition();

  const [provider, setProvider] = useState<ModelProviderId>(saved?.provider ?? "OPENAI");
  const [baseUrl, setBaseUrl] = useState(saved?.baseUrl ?? "");
  const [apiKey, setApiKey] = useState("");
  const [models, setModels] = useState<string[] | null>(null);
  const [model, setModel] = useState(saved?.model ?? "");
  const [busy, setBusy] = useState<Busy>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const info = PROVIDERS[provider];
  // A blank key reuses the saved one, but only for the same provider and URL;
  // the server enforces the same rule.
  const canReuseKey =
    saved !== null &&
    saved.provider === provider &&
    (provider !== "CUSTOM" || saved.baseUrl === baseUrl.trim().replace(/\/+$/, ""));

  function resetModels() {
    setModels(null);
    setNotice(null);
    setError(null);
  }

  async function call(method: "POST" | "PUT", url: string, extra: object = {}) {
    const response = await fetch(url, {
      method,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ provider, apiKey, baseUrl, ...extra }),
    });
    const body = (await response.json().catch(() => null)) as Record<string, unknown> | null;
    if (!response.ok) {
      throw new Error((body?.error as string) ?? "Something went wrong. Try again.");
    }
    return body ?? {};
  }

  async function checkKey() {
    setBusy("check");
    setError(null);
    setNotice(null);
    try {
      const body = await call("POST", "/api/settings/model-key/models");
      const list = (body.models as string[]) ?? [];
      setModels(list);
      if (!list.includes(model)) setModel((body.suggested as string | null) ?? "");
      if (list.length === 0) {
        setNotice("The key works, but the provider did not list any models. Type the model name.");
      }
    } catch (err) {
      setModels(null);
      setError(err instanceof Error ? err.message : "Could not check that key.");
    } finally {
      setBusy(null);
    }
  }

  async function save() {
    setBusy("save");
    setError(null);
    try {
      await call("PUT", "/api/settings/model-key", { model });
      setApiKey("");
      setModels(null);
      setNotice("Saved. New workflows and runs will use this model.");
      startTransition(() => router.refresh());
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not save.");
    } finally {
      setBusy(null);
    }
  }

  async function remove() {
    if (!confirm("Remove your key? Workflows with AI steps will stop running until you add one.")) {
      return;
    }
    setBusy("remove");
    setError(null);
    try {
      const response = await fetch("/api/settings/model-key", { method: "DELETE" });
      if (!response.ok) throw new Error();
      setNotice(null);
      setModel("");
      startTransition(() => router.refresh());
    } catch {
      setError("Could not remove the key. Try again.");
    } finally {
      setBusy(null);
    }
  }

  const keyReady = apiKey.trim() !== "" || canReuseKey;
  const urlReady = provider !== "CUSTOM" || baseUrl.trim() !== "";

  return (
    <div className="flex flex-col gap-6">
      {saved ? (
        <section className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-border bg-card p-4">
          <div className="flex min-w-0 items-center gap-3">
            <span className="flex size-9 shrink-0 items-center justify-center rounded-full bg-ok/12 text-ok">
              <Check className="size-4" aria-hidden />
            </span>
            <div className="min-w-0">
              <p className="truncate text-sm font-medium">
                {saved.model} <span className="text-muted-foreground">on {saved.providerLabel}</span>
              </p>
              <p className="truncate text-xs text-muted-foreground">
                Key {saved.keyHint}
                {saved.baseUrl ? ` · ${saved.baseUrl}` : ""}
              </p>
            </div>
          </div>
          <button type="button" className={secondaryButton} onClick={remove} disabled={busy !== null}>
            {busy === "remove" ? "Removing…" : "Remove"}
          </button>
        </section>
      ) : (
        <section className="flex items-start gap-3 rounded-2xl border border-warn/30 bg-warn/10 p-4 text-sm">
          <KeyRound className="mt-0.5 size-4 shrink-0 text-[color:var(--warn)]" aria-hidden />
          <p>
            No key yet. Add one to build workflows with AI and to run their AI steps.
            Workflows that only use integrations keep running without one.
          </p>
        </section>
      )}

      <section className="flex flex-col gap-5 rounded-2xl border border-border bg-card p-5">
        <h2 className="text-base font-semibold">{saved ? "Change key or model" : "Add a key"}</h2>

        <fieldset className="flex flex-col gap-2">
          <legend className="mb-2 text-sm font-medium">Provider</legend>
          <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
            {MODEL_PROVIDERS.map((id) => (
              <button
                key={id}
                type="button"
                aria-pressed={provider === id}
                onClick={() => {
                  setProvider(id);
                  resetModels();
                }}
                className={cn(
                  "min-h-10 rounded-xl border px-3 py-2 text-left text-sm font-medium transition-colors",
                  provider === id
                    ? "border-foreground bg-foreground text-background"
                    : "border-border bg-card hover:bg-accent",
                )}
              >
                {PROVIDERS[id].label}
              </button>
            ))}
          </div>
        </fieldset>

        {provider === "CUSTOM" ? (
          <div className="flex flex-col gap-2">
            <label htmlFor="base-url" className="text-sm font-medium">
              Base URL
            </label>
            <input
              id="base-url"
              className={field}
              placeholder="https://api.example.com/v1"
              value={baseUrl}
              onChange={(event) => {
                setBaseUrl(event.target.value);
                resetModels();
              }}
              autoComplete="off"
              spellCheck={false}
            />
            <div className="flex flex-wrap gap-1.5">
              {CUSTOM_PRESETS.map((preset) => (
                <button
                  key={preset.label}
                  type="button"
                  onClick={() => {
                    setBaseUrl(preset.baseUrl);
                    resetModels();
                  }}
                  className="rounded-full border border-border px-2.5 py-0.5 text-xs text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
                >
                  {preset.label}
                </button>
              ))}
            </div>
            <p className="text-xs text-muted-foreground">
              Any provider that speaks the OpenAI chat-completions API. Must be https.
            </p>
          </div>
        ) : null}

        <div className="flex flex-col gap-2">
          <div className="flex items-baseline justify-between gap-2">
            <label htmlFor="api-key" className="text-sm font-medium">
              API key
            </label>
            {info.keyUrl ? (
              <a
                href={info.keyUrl}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-0.5 text-xs font-medium text-brand hover:underline"
              >
                Get a {info.label} key
                <ArrowUpRight className="size-3" aria-hidden />
              </a>
            ) : null}
          </div>
          <input
            id="api-key"
            type="password"
            className={field}
            placeholder={canReuseKey ? `Leave blank to keep ${saved?.keyHint}` : info.keyPlaceholder}
            value={apiKey}
            onChange={(event) => {
              setApiKey(event.target.value);
              resetModels();
            }}
            autoComplete="off"
            spellCheck={false}
          />
        </div>

        {models === null ? (
          <div>
            <button
              type="button"
              className={primaryButton}
              onClick={checkKey}
              disabled={busy !== null || !keyReady || !urlReady}
            >
              {busy === "check" ? "Checking…" : "Check key"}
            </button>
          </div>
        ) : (
          <div className="flex flex-col gap-2">
            <label htmlFor="model" className="text-sm font-medium">
              Model
            </label>
            {models.length > 0 ? (
              <select
                id="model"
                className={field}
                value={model}
                onChange={(event) => setModel(event.target.value)}
              >
                {models.map((id) => (
                  <option key={id} value={id}>
                    {id}
                  </option>
                ))}
              </select>
            ) : (
              <input
                id="model"
                className={field}
                value={model}
                onChange={(event) => setModel(event.target.value)}
                placeholder="model-name"
                spellCheck={false}
              />
            )}
            <p className="text-xs text-muted-foreground">
              {info.webSearch
                ? "AI steps on this provider can search the web when they need current facts."
                : "AI steps on this provider cannot search the web; they work only from earlier steps' results."}
            </p>
            <div className="mt-2 flex flex-wrap gap-2">
              <button
                type="button"
                className={primaryButton}
                onClick={save}
                disabled={busy !== null || !model.trim()}
              >
                {busy === "save" ? "Saving…" : "Save"}
              </button>
              <button
                type="button"
                className={secondaryButton}
                onClick={resetModels}
                disabled={busy !== null}
              >
                Cancel
              </button>
            </div>
          </div>
        )}

        {error ? (
          <p role="alert" className="text-sm text-destructive">
            {error}
          </p>
        ) : null}
        {notice ? (
          <p role="status" className="text-sm text-muted-foreground">
            {notice}
          </p>
        ) : null}
      </section>
    </div>
  );
}
