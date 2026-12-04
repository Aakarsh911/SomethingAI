"use client";

import { AgentTrace } from "@/components/agent-trace";
import AI_Prompt from "@/components/kokonutui/ai-prompt";
import ParticleButton from "@/components/kokonutui/particle-button";
import { MODEL_KEY_MISSING } from "@/lib/ai/providers";
import type { NeededConnection } from "@/lib/mcp/needed";
import type { GeneratedTrigger } from "@/lib/workflows/schedule";
import { ArrowUpRight } from "lucide-react";
import dynamic from "next/dynamic";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useRef, useState } from "react";
import { NeededConnectionsPanel } from "../needed-connections";

const Dictaphone = dynamic(() => import("./dictaphone").then(mod => ({ default: mod.Dictaphone })), {
  ssr: false
});

type DraftStep = {
  kind: "tool" | "llm";
  serverSlug: string | null;
  toolSlug: string | null;
  purpose: string;
  after: number | null;
};

type Draft = {
  name: string;
  description: string;
  graph: unknown;
  trigger: GeneratedTrigger;
  cron: string | null;
  timezone: string | null;
  scheduleLabel: string | null;
  droppedArgs: string[];
  steps: DraftStep[];
};

type Question = {
  id: string;
  question: string;
  why: string;
  suggestion: string | null;
};

/**
 * The conversation the model sees, kept alongside the rendered turns.
 *
 * Questions are replayed as assistant turns so the model can see what it
 * asked; without them the answers arrive as context-free fragments and it
 * asks again.
 */
type Message = { role: "user" | "assistant"; content: string };

type Turn =
  | { role: "user"; text: string }
  | { role: "draft"; draft: Draft }
  | { role: "questions"; questions: Question[]; answered: boolean }
  | { role: "connect"; needs: NeededConnection[] }
  | { role: "error"; text: string; addKey?: boolean };

const BUILDER_STORAGE_KEY = "somethingai.builder.v1";

type StoredBuilder = {
  messages: Message[];
  turns: Turn[];
};

function readBuilder(): StoredBuilder | null {
  try {
    const raw = sessionStorage.getItem(BUILDER_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as StoredBuilder;
    if (!Array.isArray(parsed.messages) || !Array.isArray(parsed.turns)) {
      return null;
    }
    return parsed;
  } catch {
    return null;
  }
}

function writeBuilder(payload: StoredBuilder) {
  sessionStorage.setItem(BUILDER_STORAGE_KEY, JSON.stringify(payload));
}

function clearBuilder() {
  sessionStorage.removeItem(BUILDER_STORAGE_KEY);
}

function consumeConnectReturn(): { connected: string | null; error: string | null } {
  const url = new URL(window.location.href);
  const connected = url.searchParams.get("connected");
  const error = url.searchParams.get("error");
  if (connected || error) {
    url.searchParams.delete("connected");
    url.searchParams.delete("error");
    const next = `${url.pathname}${url.search}${url.hash}`;
    window.history.replaceState({}, "", next);
  }
  return { connected, error };
}

function questionsAsMessage(questions: Question[]): string {
  return questions.map((q) => `- (${q.id}) ${q.question}`).join("\n");
}

function answersAsMessage(questions: Question[], answers: Record<string, string>): string {
  return questions
    .map((q) => `- (${q.id}) ${answers[q.id]?.trim() || "no preference, decide for me"}`)
    .join("\n");
}

const EXAMPLES = [
  "Every Thursday morning, fetch my unread emails and create a draft summarising them",
  "Each weekday at 6pm, label anything from my manager as Follow-up",
  "When I ask, get my latest 5 emails and summarise them",
];

export function WorkflowChat() {
  const router = useRouter();
  const [turns, setTurns] = useState<Turn[]>([]);
  const [messages, setMessages] = useState<Message[]>([]);
  const [generating, setGenerating] = useState(false);
  const generatingRef = useRef(false);
  const [saving, setSaving] = useState(false);
  const [traceRun, setTraceRun] = useState(0);
  const threadRef = useRef<HTMLDivElement>(null);
  const [shouldResetTranscript, setShouldResetTranscript] = useState(false);
  const promptInputRef = useRef<HTMLTextAreaElement | null>(null);
  const stopRecordingRef = useRef<(() => void) | null>(null);
  const [isRecordinggg, setIsRecordinggg] = useState(false);
  /**
   * Sends the whole conversation, not just the latest turn.
   *
   * `next` is passed in rather than read from state because the caller has
   * just appended to it, and the state update has not committed yet.
   */
  async function send(next: Message[], display: Turn[], signal?: AbortSignal) {
    if (generatingRef.current) return;

    generatingRef.current = true;
    setTurns((prev) => {
      const base = display.length === 0
        ? prev
        : [...prev.filter((turn) => turn.role !== "connect"), ...display];
      return base;
    });
    setMessages(next);
    setGenerating(true);

    try {
      const response = await fetch("/api/workflows/generate", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        signal,
        body: JSON.stringify({
          messages: next,
          // The server only trusts this after checking it against Intl; it is
          // a hint, not an authority.
          timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
        }),
      });

      const body = (await response.json()) as {
        draft?: Draft;
        questions?: Question[];
        connections?: NeededConnection[];
        error?: string;
        code?: string;
      };

      if (response.ok && body.connections?.length) {
        setTurns((prev) => {
          const nextTurns: Turn[] = [
            ...prev.filter((turn) => turn.role !== "connect"),
            { role: "connect", needs: body.connections! },
          ];
          writeBuilder({ messages: next, turns: nextTurns });
          return nextTurns;
        });
        return;
      }

      if (response.ok && body.questions?.length) {
        const withAssistant = [
          ...next,
          { role: "assistant" as const, content: questionsAsMessage(body.questions) },
        ];
        setMessages(withAssistant);
        setTurns((prev) => {
          const nextTurns: Turn[] = [
            ...prev.filter((turn) => turn.role !== "connect"),
            { role: "questions", questions: body.questions!, answered: false },
          ];
          writeBuilder({ messages: withAssistant, turns: nextTurns });
          return nextTurns;
        });
        return;
      }

      setTurns((prev) => {
        const nextTurns: Turn[] = [
          ...prev.filter((turn) => turn.role !== "connect"),
          response.ok && body.draft
            ? { role: "draft", draft: body.draft }
            : {
                role: "error",
                text: body.error ?? "Something went wrong.",
                addKey: body.code === MODEL_KEY_MISSING,
              },
        ];
        writeBuilder({ messages: next, turns: nextTurns });
        return nextTurns;
      });
    } catch (error) {
      if (error instanceof DOMException && error.name === "AbortError") {
        return;
      }
      setTurns((prev) => [
        ...prev.filter((turn) => turn.role !== "connect"),
        { role: "error", text: "Could not reach the server." },
      ]);
    } finally {
      generatingRef.current = false;
      setGenerating(false);
    }
  }

  function persistBuilder() {
    if (messages.length === 0) return;
    writeBuilder({ messages, turns });
  }

  function continueAfterConnect() {
    if (messages.length === 0) return;
    setTraceRun((current) => current + 1);
    void send(messages, []);
  }

  useEffect(() => {
    const stored = readBuilder();
    const { connected, error } = consumeConnectReturn();
    if (!connected && !error) return;

    queueMicrotask(() => {
      if (stored) {
        setMessages(stored.messages);
        setTurns(
          error
            ? [...stored.turns, { role: "error", text: error }]
            : stored.turns,
        );
      } else if (error) {
        setTurns([{ role: "error", text: error }]);
      }

      if (stored && connected) {
        setTraceRun((current) => current + 1);
        void send(stored.messages, []);
      }
    });
  }, []);

  function generate(text: string, signal?: AbortSignal) {
    const trimmed = text.trim();
    if (!trimmed || generating) return;
    setTraceRun((current) => current + 1);
    setShouldResetTranscript(true);
    // Stop Dictaphone recording if active
    if (stopRecordingRef.current) {
      stopRecordingRef.current();
    }
    return send(
      [...messages, { role: "user", content: trimmed }],
      [{ role: "user", text: trimmed }],
      signal,
    );
  }

  /** Answers the question block at `index`, locking it so it cannot be resent. */
  function answer(index: number, questions: Question[], answers: Record<string, string>) {
    setTurns((prev) =>
      prev.map((turn, i) =>
        i === index && turn.role === "questions" ? { ...turn, answered: true } : turn,
      ),
    );
    const content = answersAsMessage(questions, answers);
    void send([...messages, { role: "user", content }], [{ role: "user", text: content }]);
  }

  async function save(draft: Draft) {
    setSaving(true);
    try {
      const response = await fetch("/api/workflows", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(draft),
      });
      const body = (await response.json()) as {
        workflow?: { id: string };
        error?: string;
      };

      if (response.ok && body.workflow) {
        clearBuilder();
        router.push(`/workflows`);
        router.refresh();
        return;
      }
      const message = body.error ?? "Could not save that workflow.";
      setTurns((prev) => [...prev, { role: "error", text: message }]);
      throw new Error(message);
    } finally {
      setSaving(false);
    }
  }

  const empty = turns.length === 0 && !generating;

  useEffect(() => {
    const thread = threadRef.current;
    if (!thread || empty) return;
    thread.scrollTo({ top: thread.scrollHeight });
  }, [turns, generating, empty]);

  return (
    <div className="mx-auto flex min-h-0 w-full max-w-2xl flex-1 flex-col px-6 min-[600px]:px-10">
      <div
        ref={threadRef}
        className="min-h-0 flex-1 overflow-y-auto overscroll-contain py-8 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      >
        {empty ? (
          <div className="flex flex-col items-center text-center">
            <h1 className="text-3xl font-semibold tracking-[-0.03em] text-foreground sm:text-4xl">
              Describe the busywork.
            </h1>
            <p className="mt-3 max-w-md text-[15px] leading-relaxed text-foreground/80">
              You will see the steps before anything is saved. Nothing runs until
              you switch it on.
            </p>
          </div>
        ) : null}

        {empty ? (
          <div className="mx-auto mt-8 flex w-full max-w-lg flex-col gap-2">
            {EXAMPLES.map((example) => (
              <button
                key={example}
                type="button"
                onClick={() => generate(example)}
                disabled={generating}
                className="flex cursor-pointer items-center gap-3 rounded-xl border border-border bg-card px-4 py-3 text-left text-sm leading-relaxed text-foreground shadow-sm transition hover:border-g-blue/50 hover:bg-g-blue/5 disabled:cursor-not-allowed disabled:opacity-50"
              >
                <span className="min-w-0 flex-1">{example}</span>
                <ArrowUpRight className="size-4 shrink-0 text-g-blue" />
              </button>
            ))}
          </div>
        ) : null}

        <div className="flex flex-col gap-8">
          {turns.map((turn, index) => {
            if (turn.role === "user") {
              return (
                <p
                  key={index}
                  className="ml-auto max-w-[88%] text-right text-[15px] leading-relaxed text-foreground"
                >
                  {turn.text}
                </p>
              );
            }

            if (turn.role === "connect") {
              return (
                <NeededConnectionsPanel
                  key={turn.needs.map((need) => need.server.id).join(",")}
                  needs={turn.needs}
                  returnTo="/workflows/new"
                  busy={generating}
                  onBeforeRedirect={persistBuilder}
                  onReady={continueAfterConnect}
                />
              );
            }

            if (turn.role === "questions") {
              return (
                <QuestionForm
                  key={index}
                  questions={turn.questions}
                  disabled={turn.answered || generating}
                  onSubmit={(answers) => answer(index, turn.questions, answers)}
                />
              );
            }

            if (turn.role === "error") {
              return (
                <div key={index} className="flex flex-col items-start gap-2">
                  <p className="text-sm text-destructive">{turn.text}</p>
                  {turn.addKey ? (
                    <Link
                      href="/settings/ai-model"
                      className="inline-flex items-center gap-1 text-sm font-medium text-brand hover:underline"
                    >
                      Add your AI key
                      <ArrowUpRight className="size-3.5" aria-hidden />
                    </Link>
                  ) : null}
                </div>
              );
            }

            const { draft } = turn;
            return (
              <div key={index} className="flex flex-col gap-4">
                <div className="flex flex-col gap-1">
                  <p className="text-base font-semibold tracking-tight text-foreground">
                    {draft.name}
                  </p>
                  <p className="text-sm text-foreground/80">
                    {draft.description}
                  </p>
                </div>

                <p className="text-xs text-foreground/75">
                  <span className="mr-1.5 inline-block size-1.5 translate-y-[-1px] rounded-full bg-g-green" />
                  {draft.scheduleLabel ?? "Runs only when you trigger it"}
                </p>

                <ol className="flex flex-col gap-3 border-l border-foreground/10 pl-4">
                  {draft.steps.map((step, i) => (
                    <li key={i} className="relative text-sm text-muted-foreground">
                      <span className="absolute top-1.5 -left-[21px] size-2 rounded-full bg-g-blue" />
                      <span className="font-mono text-[11px] text-muted-foreground">
                        {step.kind === "llm"
                          ? "model"
                          : `${step.serverSlug}/${step.toolSlug}`}
                      </span>
                      <p className="mt-0.5 text-foreground/85">{step.purpose}</p>
                      {/* Steps that follow the one just above are the usual
                          case; only call out the ones that split off. */}
                      {step.after !== i - 1 && i > 0 && (
                        <p className="mt-0.5 text-xs text-muted-foreground">
                          {step.after === null
                            ? "Also runs straight from the start"
                            : `Also runs on step ${step.after + 1}'s result`}
                        </p>
                      )}
                    </li>
                  ))}
                </ol>

                {draft.droppedArgs.length > 0 && (
                  <p className="text-sm text-muted-foreground">
                    Ignored arguments the tool does not accept:{" "}
                    <span className="font-mono text-xs break-all">
                      {draft.droppedArgs.join(", ")}
                    </span>
                  </p>
                )}

                <div className="flex flex-wrap items-center gap-3">
                  <ParticleButton
                    disabled={saving}
                    pendingLabel="Saving"
                    successLabel="Saved"
                    onClick={() => save(draft)}
                  >
                    Save workflow
                  </ParticleButton>
                  <span className="text-xs text-foreground/70">
                    Saved switched off — you enable it when you are ready.
                  </span>
                </div>
              </div>
            );
          })}

          {traceRun > 0 ? (
            <AgentTrace key={traceRun} active={generating} preset="generate" />
          ) : null}
        </div>
      </div>

      <div className="relative mx-auto mb-4 w-full shrink-0">
        <AI_Prompt
          className="py-2 mx-auto"
          commands={[]}
          defaultModel="SomethingAI"
          disabled={generating}
          headerText=""
          models={[{ name: "SomethingAI" }]}
          placeholder="Describe what you want to automate…"
          showAttach={false}
          customControls={
            <Dictaphone
              isRecordinggg={isRecordinggg}
              setIsRecordinggg={setIsRecordinggg}
              promptInputRef={promptInputRef}
              shouldReset={shouldResetTranscript}
              onStopRecording={(stopFn: () => void) => { stopRecordingRef.current = stopFn; }}
            />
          }
          onSubmit={(value, _model, options) => {
            setShouldResetTranscript(true);
            return generate(value, options.signal);
          }}
        />
      </div>
    </div>
  );
}

/**
 * Collects answers to one batch of questions.
 *
 * Every field is optional: a user who does not care should not be trapped by
 * a question the model decided to ask, so a blank answer is sent as "decide
 * for me" rather than blocking the draft.
 */
function QuestionForm({
  questions,
  disabled,
  onSubmit,
}: {
  questions: Question[];
  disabled: boolean;
  onSubmit: (answers: Record<string, string>) => void;
}) {
  const [answers, setAnswers] = useState<Record<string, string>>(() =>
    Object.fromEntries(questions.map((q) => [q.id, q.suggestion ?? ""])),
  );

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        if (!disabled) onSubmit(answers);
      }}
      className="flex flex-col gap-4"
    >
      <p className="text-sm text-muted-foreground">
        A couple of things I should not guess:
      </p>

      {questions.map((question) => (
        <label key={question.id} className="flex flex-col gap-1">
          <span className="text-sm font-medium text-foreground">
            {question.question}
          </span>
          <span className="text-xs text-subtle">{question.why}</span>
          <input
            value={answers[question.id] ?? ""}
            disabled={disabled}
            onChange={(event) =>
              setAnswers((prev) => ({ ...prev, [question.id]: event.target.value }))
            }
            placeholder={question.suggestion ?? "Leave blank to let me decide"}
            className="mt-1 w-full border-0 border-b border-foreground/15 bg-transparent px-0 py-2 text-sm text-foreground outline-none placeholder:text-muted-foreground focus:border-foreground disabled:opacity-50"
          />
        </label>
      ))}

      <button
        type="submit"
        disabled={disabled}
        className="inline-flex h-9 self-start items-center rounded-lg bg-primary px-3 text-sm font-medium text-primary-foreground transition hover:bg-primary/85 disabled:opacity-50"
      >
        {disabled ? "Answered" : "Continue"}
      </button>
    </form>
  );
}
