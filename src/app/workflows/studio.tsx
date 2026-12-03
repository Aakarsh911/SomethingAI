"use client";

import { AgentTrace } from "@/components/agent-trace";
import HoldButton from "@/components/kokonutui/hold-button";
import ParticleButton from "@/components/kokonutui/particle-button";
import {
  StatusIsland,
  type IslandTask,
} from "@/components/kokonutui/status-island";
import { RunsDashboard } from "@/components/runs-dashboard";
import type { McpServerView } from "@/lib/mcp/servers";
import { cn } from "@/lib/utils";
import type { NeededConnection } from "@/lib/mcp/needed";
import { isUnconfiguredTool, type WorkflowGraph } from "@/lib/workflows/graph";
import type { RunSummary } from "@/lib/workflows/runtime";
import type { WorkflowSchedule } from "@/lib/workflows/schedule";
import type { WorkflowVersionView } from "@/lib/workflows/store";
import { ReactFlowProvider } from "@xyflow/react";
import { ChevronDown, ChevronRight, Plus, Trash2 } from "lucide-react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  mergeNeededConnections,
  NeededConnectionsPanel,
} from "./needed-connections";
import { Dictaphone } from "./new/dictaphone";
import { requestJson } from "./request-json";
import { ScheduleContext } from "./schedule-context";
import type { SchedulePatch } from "./schedule-inspector";
import { fieldClass, primaryButtonClass, secondaryButtonClass } from "./styles";
import { WorkflowCanvas } from "./workflow-canvas";

export type WorkflowListItem = {
  id: string;
  name: string;
  updatedAt: string;
};

export type WorkflowDetail = WorkflowListItem & {
  description: string | null;
  graph: WorkflowGraph;
  schedule: WorkflowSchedule;
};

/** A finished run, remembering whether it was a test so the banner can say so. */
type RunResult = RunSummary & { dryRun: boolean };

/** What saving or restoring the graph answers with. */
type SavedGraph = {
  workflow: { graph: WorkflowGraph };
  versions: WorkflowVersionView[];
};

type ModificationQuestion = {
  id: string;
  question: string;
  why: string;
  suggestion: string | null;
};

type ModificationMessage = {
  role: "user" | "assistant";
  content: string;
};

const STUDIO_MODIFY_KEY = "somethingai.studio.modify.v1";

type StoredStudioModify = {
  workflowId: string;
  messages: ModificationMessage[];
};

function readStudioModify(): StoredStudioModify | null {
  try {
    const raw = sessionStorage.getItem(STUDIO_MODIFY_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as StoredStudioModify;
    if (!parsed.workflowId || !Array.isArray(parsed.messages)) return null;
    return parsed;
  } catch {
    return null;
  }
}

function writeStudioModify(payload: StoredStudioModify) {
  sessionStorage.setItem(STUDIO_MODIFY_KEY, JSON.stringify(payload));
}

function clearStudioModify() {
  sessionStorage.removeItem(STUDIO_MODIFY_KEY);
}

function consumeConnectReturn(): { connected: string | null; error: string | null } {
  const url = new URL(window.location.href);
  const connected = url.searchParams.get("connected");
  const error = url.searchParams.get("error");
  if (connected || error) {
    url.searchParams.delete("connected");
    url.searchParams.delete("error");
    window.history.replaceState({}, "", `${url.pathname}${url.search}${url.hash}`);
  }
  return { connected, error };
}

export function WorkflowStudio(props: {
  workflows: WorkflowListItem[];
  selected: WorkflowDetail | null;
  versions: WorkflowVersionView[];
  connections: McpServerView[];
  neededConnections?: NeededConnection[];
}) {
  // Remount when the selected workflow changes so local graph state is
  // initialized from props instead of synced in an effect.
  return <StudioInner key={props.selected?.id ?? "none"} {...props} />;
}

function StudioInner({
  workflows,
  selected,
  versions,
  connections,
  neededConnections = [],
}: {
  workflows: WorkflowListItem[];
  selected: WorkflowDetail | null;
  versions: WorkflowVersionView[];
  connections: McpServerView[];
  neededConnections?: NeededConnection[];
}) {
  const router = useRouter();
  const [displayName, setDisplayName] = useState(selected?.name ?? "");
  const [graph, setGraph] = useState<WorkflowGraph | null>(selected?.graph ?? null);
  const [schedule, setSchedule] = useState<WorkflowSchedule | null>(
    selected?.schedule ?? null,
  );
  const [localVersions, setLocalVersions] = useState(versions);
  const [saveState, setSaveState] = useState<"saved" | "saving" | "error">("saved");
  const [error, setError] = useState<string | null>(null);
  const [pendingDelete, setPendingDelete] = useState<WorkflowListItem | null>(null);
  const [canvasKey, setCanvasKey] = useState(0);
  const [modification, setModification] = useState("");
  const [modificationMessages, setModificationMessages] = useState<
    ModificationMessage[]
  >([]);
  const [modificationQuestions, setModificationQuestions] = useState<
    ModificationQuestion[]
  >([]);
  const [modifying, setModifying] = useState(false);
  const [modificationFeedback, setModificationFeedback] = useState<string | null>(
    null,
  );
  const [editNeeds, setEditNeeds] = useState<NeededConnection[]>([]);
  const [dismissedNeedsKey, setDismissedNeedsKey] = useState<string | null>(null);
  const [running, setRunning] = useState<false | "dry" | "live">(false);
  const [runResult, setRunResult] = useState<RunResult | null>(null);
  const saveTimer = useRef<number | null>(null);
  const lastSaved = useRef<string>(selected ? stableStringify(selected.graph) : "");
  const modifyingRef = useRef(false);

  // Tool steps with no tool chosen; live runs are blocked until there are none.
  const unconfigured = (graph?.nodes ?? [])
    .filter((node) => node.kind === "tool" && isUnconfiguredTool(node.toolSlug))
    .map((node) => node.label ?? node.id);

  useEffect(() => {
    return () => {
      if (saveTimer.current) window.clearTimeout(saveTimer.current);
    };
  }, []);

  async function persistGraph(next: WorkflowGraph): Promise<boolean> {
    if (!selected) return false;
    const serialized = stableStringify(next);
    if (serialized === lastSaved.current) return true;

    setSaveState("saving");
    const result = await requestJson<SavedGraph>(`/api/workflows/${selected.id}`, {
      method: "PATCH",
      body: { graph: next },
      fallback: "Could not save the workflow.",
    });
    if (!result.ok) {
      setSaveState("error");
      setError(result.error);
      return false;
    }

    lastSaved.current = stableStringify(result.data.workflow.graph);
    setLocalVersions(result.data.versions);
    setSaveState("saved");
    router.refresh();
    return true;
  }

  function queueSave(next: WorkflowGraph) {
    setGraph(next);
    setError(null);
    if (saveTimer.current) window.clearTimeout(saveTimer.current);
    saveTimer.current = window.setTimeout(() => {
      void persistGraph(next);
    }, 800);
  }

  /** Resolves to an error message for the panel, or null once saved. */
  async function saveSchedule(patch: SchedulePatch): Promise<string | null> {
    if (!selected) return "No workflow selected.";

    const result = await requestJson<{ workflow: { schedule: WorkflowSchedule } }>(
      `/api/workflows/${selected.id}`,
      { method: "PATCH", body: patch, fallback: "Could not save the schedule." },
    );
    if (!result.ok) return result.error;

    setSchedule(result.data.workflow.schedule);
    router.refresh();
    return null;
  }

  async function restore(revision: number) {
    if (!selected) return;
    setError(null);
    const result = await requestJson<SavedGraph>(
      `/api/workflows/${selected.id}/versions/${revision}/restore`,
      { method: "POST", fallback: "Could not restore that version." },
    );
    if (!result.ok) {
      setError(result.error);
      return;
    }

    setGraph(result.data.workflow.graph);
    setCanvasKey((value) => value + 1);
    lastSaved.current = stableStringify(result.data.workflow.graph);
    setLocalVersions(result.data.versions);
    setSaveState("saved");
    router.refresh();
  }

  const connectedIds = useMemo(
    () => new Set(connections.map((server) => server.id)),
    [connections],
  );
  const shownNeeds = useMemo(
    () =>
      mergeNeededConnections(neededConnections, editNeeds).filter(
        (need) =>
          need.server.connection?.status !== "CONNECTED" &&
          !connectedIds.has(need.server.id),
      ),
    [neededConnections, editNeeds, connectedIds],
  );
  const shownNeedsKey = shownNeeds.map((need) => need.server.id).join(",");
  const connectOpen = shownNeeds.length > 0 && dismissedNeedsKey !== shownNeedsKey;

  async function applyModification(messages: ModificationMessage[]) {
    if (!selected || modifyingRef.current) return;

    modifyingRef.current = true;
    setModifying(true);
    setModificationQuestions([]);
    setModificationFeedback(null);
    setError(null);
    writeStudioModify({ workflowId: selected.id, messages });

    const result = await requestJson<{
      questions?: ModificationQuestion[];
      connections?: NeededConnection[];
      workflow?: { name: string; graph: WorkflowGraph; schedule: WorkflowSchedule };
      versions?: WorkflowVersionView[];
      droppedArgs?: string[];
    }>(`/api/workflows/${selected.id}/modify`, {
      method: "POST",
      body: { messages, timezone: Intl.DateTimeFormat().resolvedOptions().timeZone },
      fallback: "Could not change the workflow.",
    });
    modifyingRef.current = false;
    setModifying(false);

    // On failure the conversation so far is kept, so a retry still carries it.
    if (!result.ok) {
      setError(result.error);
      setModificationMessages(messages);
      return;
    }

    const { questions, connections: needed, workflow, versions, droppedArgs = [] } =
      result.data;
    if (needed?.length) {
      setModificationMessages(messages);
      setEditNeeds(needed);
      return;
    }
    if (questions?.length) {
      const assistantMessage = questions
        .map((question) => `- (${question.id}) ${question.question}`)
        .join("\n");
      setModificationMessages([...messages, { role: "assistant", content: assistantMessage }]);
      setModificationQuestions(questions);
      setEditNeeds([]);
      return;
    }
    if (!workflow) {
      setError("Could not change the workflow.");
      setModificationMessages(messages);
      return;
    }

    clearStudioModify();
    setEditNeeds([]);
    setGraph(workflow.graph);
    setCanvasKey((value) => value + 1);
    setDisplayName(workflow.name);
    // An edit like "run it every Monday instead" changes the schedule too.
    setSchedule(workflow.schedule);
    lastSaved.current = stableStringify(workflow.graph);
    if (versions) setLocalVersions(versions);
    setModificationMessages([]);
    setModificationQuestions([]);
    setSaveState("saved");
    setModificationFeedback(
      droppedArgs.length
        ? `Workflow changed. Ignored unsupported arguments: ${droppedArgs.join(", ")}`
        : "Workflow changed and saved as a new graph version.",
    );
    router.refresh();
  }

  async function modifyWorkflow(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!selected || !graph || modifying) return;

    const instruction = modification.trim();
    if (!instruction) return;

    // The model must edit the same graph the user can see. Flush a pending
    // drag/add/delete before the server loads the workflow as its baseline.
    if (saveTimer.current) {
      window.clearTimeout(saveTimer.current);
      saveTimer.current = null;
    }
    const saved = await persistGraph(graph);
    if (!saved) return;

    const messages: ModificationMessage[] = [
      ...modificationMessages,
      { role: "user", content: instruction },
    ];
    setModification("");
    await applyModification(messages);
  }

  function continueAfterConnect() {
    if (selected && modificationMessages.length > 0) {
      void applyModification(modificationMessages);
      return;
    }
    router.refresh();
  }

  useEffect(() => {
    const stored = readStudioModify();
    const { connected, error: returnedError } = consumeConnectReturn();
    queueMicrotask(() => {
      if (returnedError) setError(returnedError);
      if (stored && selected && stored.workflowId === selected.id) {
        setModificationMessages(stored.messages);
        if (connected) void applyModification(stored.messages);
      } else if (connected) {
        router.refresh();
      }
    });
    // OAuth return is handled once when this workflow screen mounts.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  /**
   * Runs the workflow and waits for the result.
   *
   * A pending autosave is flushed first, for the same reason the AI edit does
   * it: the run executes the saved graph, and running a version the user
   * cannot see on the canvas would be indefensible.
   */
  async function runNow(dryRun: boolean) {
    if (!selected || !graph || running) {
      throw new Error("Nothing to run yet.");
    }

    setRunning(dryRun ? "dry" : "live");
    setRunResult(null);
    setError(null);

    if (saveTimer.current) {
      window.clearTimeout(saveTimer.current);
      saveTimer.current = null;
    }

    if (!(await persistGraph(graph))) {
      setRunning(false);
      throw new Error("Could not save before running.");
    }

    // A run that outlasts the server's wait answers 202: a message, no `run`.
    const result = await requestJson<{ run?: RunSummary; error?: string }>(
      `/api/workflows/${selected.id}/run`,
      { method: "POST", body: { dryRun }, fallback: "Could not run the workflow." },
    );
    setRunning(false);

    if (!result.ok) {
      setError(result.error);
      throw new Error(result.error);
    }
    if (!result.data.run) {
      const message = result.data.error ?? "Could not run the workflow.";
      setError(message);
      throw new Error(message);
    }
    setRunResult({ ...result.data.run, dryRun });
    router.refresh();
    if (result.data.run.status === "FAILED") {
      throw new Error(result.data.run.error ?? "Run failed.");
    }
  }

  async function confirmDelete() {
    if (!pendingDelete) return;

    const result = await requestJson<{ ok: true }>(`/api/workflows/${pendingDelete.id}`, {
      method: "DELETE",
      fallback: "Could not delete the workflow.",
    });
    if (!result.ok) {
      setError(result.error);
      setPendingDelete(null);
      return;
    }

    const deletedId = pendingDelete.id;
    setPendingDelete(null);
    if (selected?.id === deletedId) {
      router.push("/workflows");
    }
    router.refresh();
  }

  const islandTasks = useMemo<IslandTask[]>(() => {
    if (running !== false) {
      return [
        {
          id: "run",
          label: running === "dry" ? "Walking the graph" : "Running workflow",
          detail: displayName,
          status: "running",
        },
      ];
    }
    if (!runResult) return [];
    return [
      {
        id: runResult.runId,
        label: runResult.dryRun ? "Test run" : "Run",
        detail:
          runResult.status === "SUCCEEDED"
            ? runResult.dryRun
              ? "Nothing was sent"
              : "Finished"
            : (runResult.error ?? "Failed"),
        status: runResult.status === "SUCCEEDED" ? "done" : "error",
        action: { label: "Dismiss", onClick: () => setRunResult(null) },
      },
    ];
  }, [displayName, runResult, running]);

  const modificationInputRef = useRef<HTMLInputElement>(null);
  const [isSidebarVisible, setIsSidebarVisible] = useState(true);
  const [isRecordinggg, setIsRecordinggg] = useState(false);
  const stopRecordingRef = useRef<(() => void) | null>(null);
  const [showRuns, setShowRuns] = useState(true);

  function stopRecordingOnSubmit() {
    if (stopRecordingRef.current) {
      stopRecordingRef.current();
    }
  }

  return (
    <div className="flex h-full overflow-hidden bg-canvas">
      {isSidebarVisible && <aside className={cn("flex w-64 shrink-0 flex-col border-r border-border bg-background transition-all", isSidebarVisible ? "block" : "hidden")}>
        <div className="flex items-center justify-between px-4 pt-4 pb-3">
          <div className="flex items-center justify-between w-full">
            <p className="text-sm font-semibold text-foreground">Workflows <span className="text-xs text-muted-foreground"> ({workflows.length})</span></p>
            <button onClick={() => setIsSidebarVisible(!isSidebarVisible)}
              className="text-2xl font-medium hover:text-gray-500 cursor-pointer"
              id="toggleBtn"
              aria-label="Toggle Sidebar">☰</button>
          </div>
        </div>
        <div className="px-3 pb-3">
          <Link href="/workflows/new" className={`${primaryButtonClass} w-full gap-1.5`}>
            <Plus className="size-3.5" />
            New workflow
          </Link>
        </div>

        <nav className="flex-1 overflow-y-auto px-2 pb-4">
          {workflows.length === 0 ? (
            <p className="px-2 py-6 text-sm text-muted-foreground">
              Nothing here yet. New workflow starts from a description.
            </p>
          ) : (
            <ul className="flex flex-col">
              {workflows.map((workflow) => {
                const active = selected?.id === workflow.id;
                return (
                  <li key={workflow.id} className={`group flex items-center ${active
                    ? "border-g-blue bg-g-blue/8"
                    : "border-transparent hover:bg-muted"}`}>
                    <Link
                      href={`/workflows/${workflow.id}`}
                      className={cn(
                        "min-w-0 flex-1 border-l-2 px-3 py-2.5 transition-colors",
                      )}
                    >
                      <span className="block truncate text-sm font-medium text-foreground">
                        {workflow.name}
                      </span>
                      <span className="mt-0.5 block text-xs text-muted-foreground">
                        {relativeTime(workflow.updatedAt)}
                      </span>
                    </Link>
                    <button
                      type="button"
                      className="mr-1 rounded-md p-2 text-muted-foreground opacity-0 transition group-hover:opacity-100 hover:bg-destructive/10 hover:text-destructive"
                      onClick={() => setPendingDelete(workflow)}
                      aria-label={`Delete ${workflow.name}`}
                    >
                      <Trash2 className="size-3.5" />
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </nav>

        {selected && (
          <div className="border-t border-border">
            <button
              onClick={() => setShowRuns(!showRuns)}
              className="flex w-full items-center justify-between px-4 py-3 text-sm font-semibold text-foreground hover:bg-muted/50 transition-colors"
            >
              <span>Recent runs</span>
              {showRuns ? (
                <ChevronDown className="size-4 text-muted-foreground" />
              ) : (
                <ChevronRight className="size-4 text-muted-foreground" />
              )}
            </button>
            {showRuns && <RunsDashboard workflowId={selected.id} />}
          </div>
        )}
      </aside>}

      <section className="flex min-w-0 flex-1 flex-col">
        {selected && graph ? (
          <>
            <header className="relative flex flex-wrap items-center justify-between gap-3 border-b border-border bg-card/75 px-5 py-3 backdrop-blur-xl">
              {!isSidebarVisible && (
                <button onClick={() => setIsSidebarVisible(true)}
                  className="mr-3 text-2xl font-medium hover:text-gray-500 cursor-pointer"
                  id="toggleBtn"
                  aria-label="Toggle Sidebar">☰</button>
              )}
              <div className="min-w-0">
                <h1 className="truncate text-base font-semibold tracking-tight">
                  {displayName}
                </h1>
                <p className="mt-0.5 flex items-center gap-1.5 text-xs text-muted-foreground">
                  <span
                    className={cn(
                      "size-1.5 rounded-full",
                      saveState === "saving" &&
                      "animate-[pulse-live_1.2s_ease-in-out_infinite] bg-warn",
                      saveState === "error" && "bg-destructive",
                      saveState === "saved" && "bg-ok",
                    )}
                  />
                  {saveState === "saving"
                    ? "Saving…"
                    : saveState === "error"
                      ? "Save failed"
                      : `Saved · version ${localVersions[0]?.revision ?? 1}`}
                </p>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {localVersions.length > 1 ? (
                  <label className="flex items-center gap-2 text-xs text-muted-foreground">
                    History
                    <select
                      className={`${fieldClass} h-9 w-auto`}
                      defaultValue=""
                      onChange={(event) => {
                        const revision = Number(event.target.value);
                        event.target.value = "";
                        if (revision) void restore(revision);
                      }}
                    >
                      <option value="" disabled>
                        Restore a version
                      </option>
                      {localVersions.map((version) => (
                        <option key={version.id} value={version.revision}>
                          v{version.revision}
                          {version.note ? ` · ${version.note}` : ""}
                        </option>
                      ))}
                    </select>
                  </label>
                ) : null}
                {shownNeeds.length > 0 ? (
                  <button
                    type="button"
                    onClick={() => setDismissedNeedsKey(null)}
                    className="inline-flex items-center gap-1.5 rounded-full border border-brand/30 bg-brand/10 px-2.5 py-1 text-xs text-brand"
                  >
                    {shownNeeds.length} connection
                    {shownNeeds.length === 1 ? "" : "s"} needed
                  </button>
                ) : null}
                {unconfigured.length > 0 ? (
                  <span
                    className="inline-flex items-center gap-1.5 rounded-full border border-warn/30 bg-warn/10 px-2.5 py-1 text-xs text-[color:var(--warn)]"
                    title={unconfigured.join(", ")}
                  >
                    {unconfigured.length} step
                    {unconfigured.length === 1 ? "" : "s"} need a tool
                  </span>
                ) : null}
                <ParticleButton
                  variant="outline"
                  size="lg"
                  className="h-9"
                  disabled={running !== false}
                  pendingLabel="Testing"
                  successLabel="Tested"
                  errorLabel="Failed"
                  particles={false}
                  onClick={() => runNow(true)}
                  title="Walk the workflow without calling any tool or sending anything"
                >
                  Test run
                </ParticleButton>
                <ParticleButton
                  size="lg"
                  className="h-9"
                  disabled={
                    running !== false ||
                    unconfigured.length > 0 ||
                    shownNeeds.length > 0
                  }
                  pendingLabel="Running"
                  successLabel="Finished"
                  errorLabel="Failed"
                  onClick={() => runNow(false)}
                  title={
                    shownNeeds.length > 0
                      ? "Connect the integrations this workflow uses before running"
                      : unconfigured.length > 0
                        ? "Every step needs a tool before this can run"
                        : undefined
                  }
                >
                  Run now
                </ParticleButton>
              </div>
            </header>

            {error ? (
              <p className="border-b border-destructive/20 bg-destructive/10 px-4 py-2 text-sm text-destructive">
                {error}
              </p>
            ) : null}

            {runResult?.output || (runResult && runResult.steps.length > 0) ? (
              <div className="border-b border-border bg-card px-4 py-3 text-sm text-muted-foreground">
                {runResult.error ? (
                  <p className="text-destructive">{runResult.error}</p>
                ) : null}
                {runResult.output ? (
                  <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-muted px-3 py-2 font-sans text-sm text-foreground">
                    {runResult.output}
                  </pre>
                ) : null}
                <details className="mt-2">
                  <summary className="cursor-pointer text-xs">
                    {runResult.steps.length} step
                    {runResult.steps.length === 1 ? "" : "s"}
                  </summary>
                  <ol className="mt-1 flex flex-col gap-2 text-xs">
                    {runResult.steps.map((step) => (
                      <li key={step.nodeId}>
                        <span className="font-mono">{step.toolSlug ?? "model"}</span>{" "}
                        {step.status.toLowerCase()}
                        {step.error ? ` — ${step.error}` : ""}
                        {step.output ? (
                          <pre className="mt-0.5 max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-md bg-muted px-2 py-1 font-mono text-[11px]">
                            {step.output}
                          </pre>
                        ) : null}
                      </li>
                    ))}
                  </ol>
                </details>
              </div>
            ) : null}

            <div className="relative min-h-0 flex-1">
              {islandTasks.length > 0 ? (
                <div className="pointer-events-none absolute inset-x-0 top-4 z-20 flex justify-center">
                  <div className="pointer-events-auto">
                    <StatusIsland
                      tasks={islandTasks}
                      onDismiss={() => setRunResult(null)}
                    />
                  </div>
                </div>
              ) : null}
              <ReactFlowProvider>
                <ScheduleContext.Provider value={schedule}>
                  <WorkflowCanvas
                    key={canvasKey}
                    graph={graph}
                    connections={connections}
                    onChange={queueSave}
                    schedule={schedule}
                    onSaveSchedule={saveSchedule}
                  />
                </ScheduleContext.Provider>
              </ReactFlowProvider>
              {shownNeeds.length > 0 && connectOpen ? (
                <div className="pointer-events-none absolute inset-x-0 bottom-4 z-30 flex justify-center px-4">
                  <div className="pointer-events-auto w-full max-w-lg max-h-[min(22rem,42vh)] overflow-y-auto overflow-x-hidden rounded-2xl shadow-xl">
                    <NeededConnectionsPanel
                      key={shownNeedsKey}
                      needs={shownNeeds}
                      returnTo={selected ? `/workflows/${selected.id}` : "/workflows"}
                      busy={modifying}
                      onDismiss={() => setDismissedNeedsKey(shownNeedsKey)}
                      onBeforeRedirect={() => {
                        if (selected && modificationMessages.length > 0) {
                          writeStudioModify({
                            workflowId: selected.id,
                            messages: modificationMessages,
                          });
                        }
                      }}
                      onReady={continueAfterConnect}
                    />
                  </div>
                </div>
              ) : null}
              {modifying ? (
                <div
                  className="absolute inset-x-0 bottom-4 z-40 flex justify-center px-4"
                  aria-label="Changing workflow"
                >
                  <div className="w-full max-w-md rounded-2xl border border-border bg-card px-4 py-3 shadow-lg">
                    <AgentTrace active preset="modify" />
                  </div>
                </div>
              ) : null}
            </div>

            <div className="shrink-0 border-t border-border bg-card/70 px-5 py-4 backdrop-blur-xl">
              {modificationQuestions.length > 0 ? (
                <div className="mx-auto mb-3 max-w-3xl rounded-xl border border-border bg-muted/70 px-3 py-2">
                  <p className="mb-1 text-xs font-medium text-foreground">
                    I need one detail before changing it:
                  </p>
                  {modificationQuestions.map((question) => (
                    <p key={question.id} className="text-xs text-muted-foreground">
                      {question.question}
                      {question.suggestion ? ` (Suggested: ${question.suggestion})` : ""}
                    </p>
                  ))}
                </div>
              ) : null}

              {modificationFeedback ? (
                <p className="mx-auto mb-2 max-w-3xl text-xs text-ok">
                  {modificationFeedback}
                </p>
              ) : null}

              <form
                className="glass mx-auto flex max-w-3xl items-center gap-2 rounded-2xl p-1.5"
                onSubmit={modifyWorkflow}
              >
                <div className="flex justify-between w-full">
                  <input
                    ref={modificationInputRef}
                    value={modification}
                    onChange={(event) => setModification(event.target.value)}
                    disabled={modifying}
                    aria-label="Describe a workflow change"
                    placeholder={
                      modificationQuestions.length > 0
                        ? "Answer here…"
                        : "Describe a change, e.g. “add a step that summarizes the emails”…"
                    }
                    className="h-10 min-w-0 flex-1 bg-transparent px-3 text-sm text-foreground outline-none placeholder:text-muted-foreground"
                  />
                  <div className="flex ml-auto">
                    <Dictaphone
                      promptInputRef={modificationInputRef}
                      isRecordinggg={isRecordinggg}
                      setIsRecordinggg={setIsRecordinggg}
                      onStopRecording={(stopFn: () => void) => { stopRecordingRef.current = stopFn; }}
                    />
                    <button
                      type="submit"
                      onClick={stopRecordingOnSubmit}
                      className={primaryButtonClass}
                      disabled={modifying || !modification.trim()}
                    >
                      {modifying ? "Changing…" : "Change"}
                    </button>
                  </div>

                </div>
              </form>
            </div>
          </>
        ) : (
          <div className="studio-wash relative flex flex-1 flex-col items-center justify-center px-10">
            {!isSidebarVisible && (
              <button
                onClick={() => setIsSidebarVisible(true)}
                className="absolute top-4 left-4 text-2xl font-medium hover:text-gray-500 cursor-pointer"
                aria-label="Open Sidebar"
              >☰</button>
            )}
            <div className="relative max-w-md">
              <h1 className="text-2xl font-semibold tracking-tight text-foreground">
                Open a workflow
              </h1>
              <p className="mt-2 text-sm leading-relaxed text-foreground/80">
                Pick one from the list, or describe a new one. On the canvas,
                right-click to add a tool and drag between the handles to connect
                steps.
              </p>
              <Link
                href="/workflows/new"
                className={`${primaryButtonClass} mt-5 inline-flex gap-1.5`}
              >
                <Plus className="size-3.5" />
                New workflow
              </Link>
            </div>
            {error ? <p className="relative mt-4 text-sm text-destructive">{error}</p> : null}
          </div>
        )}
      </section>

      {pendingDelete ? (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-foreground/30 px-4 backdrop-blur-sm"
          role="dialog"
          aria-modal="true"
          aria-labelledby="delete-workflow-title"
        >
          <div className="w-full max-w-sm rounded-2xl border border-border bg-card p-5 shadow-xl">
            <h2 id="delete-workflow-title" className="text-base font-semibold">
              Delete {pendingDelete.name}?
            </h2>
            <p className="mt-2 text-sm text-muted-foreground">
              This removes the workflow, its version history, and any run logs.
              Hold to confirm — it cannot be undone.
            </p>
            <div className="mt-5 flex flex-col gap-2 sm:flex-row sm:justify-end">
              <button
                type="button"
                className={secondaryButtonClass}
                onClick={() => setPendingDelete(null)}
              >
                Cancel
              </button>
              <HoldButton
                variant="red"
                className="min-w-40"
                holdDuration={1100}
                onHoldComplete={() => void confirmDelete()}
              >
                Hold to delete
              </HoldButton>
            </div>
          </div>
        </div>
      ) : null}
    </div>
  );
}

function relativeTime(iso: string): string {
  const delta = Date.now() - new Date(iso).getTime();
  const minutes = Math.max(0, Math.round(delta / 60_000));
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.round(minutes / 60);
  if (hours < 24) return `${hours}h ago`;
  const days = Math.round(hours / 24);
  return `${days}d ago`;
}

function stableStringify(value: unknown): string {
  return JSON.stringify(sortValue(value));
}

function sortValue(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sortValue);
  if (value && typeof value === "object") {
    return Object.fromEntries(
      Object.entries(value as Record<string, unknown>)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([key, nested]) => [key, sortValue(nested)]),
    );
  }
  return value;
}
