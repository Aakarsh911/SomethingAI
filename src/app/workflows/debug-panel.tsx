"use client";

import { useEffect, useState } from "react";
import { ChevronRight, Copy, X } from "lucide-react";
import type { RunStatus, WorkflowTrigger } from "@/generated/prisma/enums";
import type { DebugCall, DebugRun, DebugStep } from "@/lib/workflows/run-debug";
import { cn } from "@/lib/utils";
import { requestJson } from "./request-json";
import { fieldClass } from "./styles";

type RunHeader = {
  id: string;
  status: RunStatus;
  trigger: WorkflowTrigger;
  dryRun: boolean;
  createdAt: string;
};

const POLL_MS = 1000;

function isLive(status: RunStatus | undefined): boolean {
  return status === "QUEUED" || status === "RUNNING";
}

/**
 * Shows one run step by step: what each step got, what it produced, every
 * tool and model call inside it, and where it failed or stalled. Follows a
 * live run by polling until it finishes.
 */
export function DebugPanel({
  workflowId,
  runId,
  listKey,
  onSelectRun,
  onClose,
}: {
  workflowId: string;
  runId: string | null;
  /** Changes when a run starts, so the picker lists it. */
  listKey: number;
  onSelectRun: (runId: string) => void;
  onClose: () => void;
}) {
  const [runs, setRuns] = useState<RunHeader[]>([]);
  const [run, setRun] = useState<DebugRun | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [copied, setCopied] = useState(false);

  // Run picker; opens the newest run when none is chosen.
  useEffect(() => {
    let cancelled = false;
    void requestJson<{ runs: RunHeader[] }>(`/api/workflows/${workflowId}/runs`, {
      method: "GET",
      fallback: "Could not load runs.",
    }).then((result) => {
      if (cancelled) return;
      if (!result.ok) {
        setError(result.error);
        return;
      }
      setRuns(result.data.runs);
      if (!runId && result.data.runs[0]) onSelectRun(result.data.runs[0].id);
    });
    return () => {
      cancelled = true;
    };
    // onSelectRun is a fresh closure each render; listKey is the real trigger.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [workflowId, listKey]);

  // Loads the chosen run and polls it until it finishes.
  useEffect(() => {
    if (!runId) return;
    let cancelled = false;
    let timer: number | undefined;

    async function load() {
      const result = await requestJson<{ run: DebugRun }>(
        `/api/workflows/${workflowId}/runs/${runId}`,
        { method: "GET", fallback: "Could not load the run." },
      );
      if (cancelled) return;
      if (!result.ok) {
        setError(result.error);
        return;
      }
      setError(null);
      setRun(result.data.run);
      if (isLive(result.data.run.status)) {
        timer = window.setTimeout(load, POLL_MS);
      } else {
        // Refresh the picker's status for this run.
        setRuns((current) =>
          current.map((entry) =>
            entry.id === result.data.run.id ? { ...entry, status: result.data.run.status } : entry,
          ),
        );
      }
    }

    void load();
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [workflowId, runId]);

  // Ticks elapsed times while anything is still running.
  const ticking = isLive(run?.status) || run?.steps.some((step) => step.status === "RUNNING");
  useEffect(() => {
    if (!ticking) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [ticking]);

  const shown = run && run.id === runId ? run : null;

  async function copyRun() {
    if (!shown) return;
    await navigator.clipboard.writeText(JSON.stringify(shown, null, 2));
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  }

  return (
    <aside className="absolute inset-y-0 right-0 z-30 flex w-full max-w-[32rem] flex-col border-l border-border bg-background/95 shadow-xl backdrop-blur-xl">
      <header className="flex items-center gap-2 border-b border-border px-4 py-3">
        <p className="text-sm font-semibold">Debug</p>
        <select
          className={`${fieldClass} h-8 min-w-0 flex-1 text-xs`}
          value={runId ?? ""}
          onChange={(event) => onSelectRun(event.target.value)}
          aria-label="Choose a run"
        >
          {runs.length === 0 ? <option value="">No runs yet</option> : null}
          {runs.map((entry) => (
            <option key={entry.id} value={entry.id}>
              {new Date(entry.createdAt).toLocaleString()} · {entry.trigger.toLowerCase()}
              {entry.dryRun ? " · test" : ""} · {entry.status.toLowerCase()}
            </option>
          ))}
        </select>
        <button
          type="button"
          className="rounded-md p-1.5 text-muted-foreground hover:bg-muted hover:text-foreground disabled:opacity-40"
          onClick={() => void copyRun()}
          disabled={!shown}
          title="Copy this run as JSON"
        >
          {copied ? <span className="text-xs">Copied</span> : <Copy className="size-4" />}
        </button>
        <button
          type="button"
          className="rounded-md p-1.5 text-muted-foreground hover:bg-muted hover:text-foreground"
          onClick={onClose}
          aria-label="Close debug panel"
        >
          <X className="size-4" />
        </button>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3">
        {error ? <p className="mb-3 text-sm text-destructive">{error}</p> : null}
        {!runId ? (
          <p className="text-sm text-muted-foreground">
            Start a test run or a live run with debug on, or pick an earlier run above.
          </p>
        ) : !shown ? (
          <p className="text-sm text-muted-foreground">Loading…</p>
        ) : (
          <RunView run={shown} now={now} />
        )}
      </div>
    </aside>
  );
}

function RunView({ run, now }: { run: DebugRun; now: number }) {
  const total = run.steps.length + run.notReached.length;
  const queuedFor = now - new Date(run.createdAt).getTime();

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
        <StatusPill status={run.status} />
        {run.dryRun ? <span>test run</span> : null}
        <span>
          {run.steps.length} of {total} step{total === 1 ? "" : "s"} started
        </span>
        <span>· {duration(run.startedAt, run.finishedAt, now)}</span>
      </div>

      {run.status === "QUEUED" && queuedFor > 10_000 ? (
        <p className="rounded-lg border border-warn/30 bg-warn/10 px-3 py-2 text-xs">
          No worker has picked this run up for {formatMs(queuedFor)}. Is the worker running?
        </p>
      ) : null}

      {run.error ? (
        <p className="whitespace-pre-wrap break-words rounded-lg border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
          {run.error}
        </p>
      ) : null}

      <ol className="flex flex-col gap-2">
        {run.steps.map((step, index) => (
          <StepCard
            key={step.nodeId}
            step={step}
            index={index + 1}
            runFinished={!isLive(run.status)}
            now={now}
          />
        ))}
      </ol>

      {run.notReached.length > 0 ? (
        <div className="text-xs text-muted-foreground">
          <p className="font-medium">{isLive(run.status) ? "Still to come" : "Never reached"}</p>
          <ul className="mt-1 flex flex-col gap-0.5">
            {run.notReached.map((node) => (
              <li key={node.nodeId} className="flex items-center gap-2">
                <span className="size-1.5 rounded-full bg-muted-foreground/40" />
                {node.label}
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {run.output ? <Block title="Run output" value={run.output} /> : null}
    </div>
  );
}

function StepCard({
  step,
  index,
  runFinished,
  now,
}: {
  step: DebugStep;
  index: number;
  runFinished: boolean;
  now: number;
}) {
  const needsLook = step.status === "FAILED" || step.status === "RUNNING";
  const [open, setOpen] = useState(needsLook);
  // A step still RUNNING after its run ended was cut off mid-call.
  const abandoned = runFinished && step.status === "RUNNING";

  return (
    <li
      className={cn(
        "rounded-xl border bg-card",
        step.status === "FAILED" || abandoned
          ? "border-destructive/40"
          : step.status === "RUNNING"
            ? "border-warn/40"
            : "border-border",
      )}
    >
      <button
        type="button"
        className="flex w-full items-center gap-2 px-3 py-2 text-left"
        onClick={() => setOpen((value) => !value)}
        aria-expanded={open}
      >
        <ChevronRight
          className={cn("size-3.5 shrink-0 text-muted-foreground transition", open && "rotate-90")}
        />
        <span className="w-5 shrink-0 text-xs tabular-nums text-muted-foreground">{index}</span>
        <StatusDot status={abandoned ? "FAILED" : step.status} />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-medium">{step.label}</span>
          <span className="block truncate font-mono text-[11px] text-muted-foreground">
            {step.toolSlug ?? step.kind}
            {step.calls.length > 0
              ? ` · ${step.calls.length} call${step.calls.length === 1 ? "" : "s"}`
              : ""}
          </span>
        </span>
        <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
          {duration(step.startedAt, step.finishedAt, now)}
        </span>
      </button>

      {abandoned ? (
        <p className="px-3 pb-2 text-xs text-destructive">
          This step never finished: the run stopped while it was still waiting.
          {step.calls.some((call) => !call.finishedAt)
            ? " The unfinished call is marked below."
            : ""}
        </p>
      ) : null}
      {step.error ? (
        <p className="whitespace-pre-wrap break-words px-3 pb-2 text-xs text-destructive">
          {step.error}
        </p>
      ) : null}

      {open ? (
        <div className="flex flex-col gap-2 border-t border-border px-3 py-2">
          {step.input ? <Block title="Input" value={step.input} /> : null}
          {step.output ? <Block title="Output" value={step.output} /> : null}
          {!step.input && !step.output && step.calls.length === 0 ? (
            <p className="text-xs text-muted-foreground">Nothing recorded yet.</p>
          ) : null}
          {step.calls.length > 0 ? (
            <div>
              <p className="mb-1 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
                Calls
              </p>
              <ol className="flex flex-col gap-1.5">
                {step.calls.map((call, i) => (
                  <CallRow key={i} call={call} index={i + 1} now={now} />
                ))}
              </ol>
            </div>
          ) : null}
        </div>
      ) : null}
    </li>
  );
}

const CALL_KIND: Record<DebugCall["kind"], string> = {
  tool: "tool",
  model: "model",
  repair: "fix arguments",
};

function CallRow({ call, index, now }: { call: DebugCall; index: number; now: number }) {
  const waiting = !call.finishedAt;
  return (
    <li
      className={cn(
        "rounded-lg border px-2 py-1.5 text-xs",
        call.error
          ? "border-destructive/30 bg-destructive/5"
          : waiting
            ? "border-warn/40 bg-warn/10"
            : "border-border bg-muted/40",
      )}
    >
      <div className="flex items-center gap-2">
        <span className="tabular-nums text-muted-foreground">#{index}</span>
        <span className="font-medium">{CALL_KIND[call.kind] ?? call.kind}</span>
        {call.tool ? <span className="truncate font-mono text-[11px]">{call.tool}</span> : null}
        {call.item ? <span className="text-muted-foreground">item {call.item}</span> : null}
        <span className="ml-auto shrink-0 tabular-nums text-muted-foreground">
          {waiting ? `waiting ${duration(call.startedAt, null, now)}` : duration(call.startedAt, call.finishedAt ?? null, now)}
        </span>
      </div>
      {call.error ? (
        <p className="mt-1 whitespace-pre-wrap break-words text-destructive">{call.error}</p>
      ) : null}
      <details className="mt-1">
        <summary className="cursor-pointer text-[11px] text-muted-foreground">Sent and received</summary>
        <div className="mt-1 flex flex-col gap-1.5">
          <Block title="Sent" value={show(call.input)} />
          {waiting ? null : <Block title="Received" value={show(call.output)} />}
        </div>
      </details>
    </li>
  );
}

function Block({ title, value }: { title: string; value: string | null }) {
  return (
    <div>
      <p className="mb-0.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
        {title}
      </p>
      <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-md bg-muted px-2 py-1.5 font-mono text-[11px] text-foreground">
        {value ?? "(nothing)"}
      </pre>
    </div>
  );
}

const STATUS_COLOR: Record<RunStatus, string> = {
  QUEUED: "bg-muted-foreground/40",
  RUNNING: "bg-warn animate-[pulse-live_1.2s_ease-in-out_infinite]",
  SUCCEEDED: "bg-ok",
  FAILED: "bg-destructive",
  CANCELED: "bg-muted-foreground/40",
};

function StatusDot({ status }: { status: RunStatus }) {
  return <span className={cn("size-2 shrink-0 rounded-full", STATUS_COLOR[status])} />;
}

function StatusPill({ status }: { status: RunStatus }) {
  return (
    <span className="inline-flex items-center gap-1.5 rounded-full border border-border px-2 py-0.5 text-foreground">
      <StatusDot status={status} />
      {status.toLowerCase()}
    </span>
  );
}

function show(value: unknown): string | null {
  if (value === null || value === undefined) return null;
  return typeof value === "string" ? value : JSON.stringify(value, null, 2);
}

function duration(start: string | null, end: string | null, now: number): string {
  if (!start) return "";
  const finish = end ? new Date(end).getTime() : now;
  return formatMs(Math.max(0, finish - new Date(start).getTime()));
}

function formatMs(ms: number): string {
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  const minutes = Math.floor(ms / 60_000);
  const seconds = Math.round((ms % 60_000) / 1000);
  return `${minutes}m ${seconds}s`;
}
