// Package runner connects the engine to the database, Composio and each
// user's own AI provider,
// and runs three loops:
//
//   - schedule: turns due workflows into QUEUED runs.
//   - claim:    executes QUEUED runs, up to Concurrency at once.
//   - reap:     fails runs whose worker died mid-run.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"somethingai/worker/internal/composio"
	"somethingai/worker/internal/engine"
	"somethingai/worker/internal/graph"
	"somethingai/worker/internal/llm"
	"somethingai/worker/internal/schedule"
	"somethingai/worker/internal/secret"
	"somethingai/worker/internal/store"
)

type Config struct {
	Concurrency      int
	PollInterval     time.Duration
	ScheduleInterval time.Duration
	// MisfireGrace: slots later than this are skipped.
	MisfireGrace time.Duration
	ReapInterval time.Duration
	// StepTimeout caps a single tool or model call.
	StepTimeout time.Duration
	// RunTimeout caps a whole run; one older than this plus ReapGrace is dead.
	RunTimeout time.Duration
	ReapGrace  time.Duration
	// MaxTokensPerRun stops a run once its model steps have billed this many
	// tokens in total, so a chatty prompt (or one stuck looping) cannot run
	// up an unbounded OpenAI bill. Zero or negative means no limit.
	MaxTokensPerRun int
}

type Runner struct {
	cfg      Config
	store    *store.Store
	composio *composio.Client
	// keys decrypts users' saved AI keys; nil when the worker was started
	// without MCP_TOKEN_ENCRYPTION_KEY, which fails model steps only.
	keys *secret.Key
	log  *slog.Logger

	slots chan struct{}
	wake  chan struct{}
	wg    sync.WaitGroup
}

func New(cfg Config, st *store.Store, cc *composio.Client, keys *secret.Key, log *slog.Logger) *Runner {
	return &Runner{
		cfg:      cfg,
		store:    st,
		composio: cc,
		keys:     keys,
		log:      log,
		slots:    make(chan struct{}, cfg.Concurrency),
		wake:     make(chan struct{}, 1),
	}
}

// Run blocks until ctx is cancelled, then stops claiming and waits for
// in-flight runs. Those are not cancelled: cutting one off mid-step could
// send an email the run log never records.
func (r *Runner) Run(ctx context.Context) {
	r.reap(ctx)

	var loops sync.WaitGroup
	loops.Add(3)
	go func() { defer loops.Done(); r.every(ctx, r.cfg.ScheduleInterval, r.schedule) }()
	go func() { defer loops.Done(); r.claimLoop(ctx) }()
	go func() { defer loops.Done(); r.every(ctx, r.cfg.ReapInterval, r.reap) }()
	loops.Wait()

	r.log.Info("waiting for in-flight runs")
	r.wg.Wait()
}

func (r *Runner) every(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	fn(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fn(ctx)
		}
	}
}

func (r *Runner) schedule(ctx context.Context) {
	now := time.Now()
	n, skipped, err := r.store.EnqueueDue(ctx, now, now.Add(-r.cfg.MisfireGrace), 100, func(w store.DueWorkflow) *time.Time {
		// No next slot unless on a recurring schedule; a ONCE run is its only slot.
		if w.Trigger != "SCHEDULE" || w.Cron == nil || w.Timezone == nil {
			return nil
		}
		next, err := schedule.Next(*w.Cron, *w.Timezone, now)
		if err != nil {
			// The app validated this on save, so the two cron libraries
			// disagree. Run this slot, clear the rest, and log it.
			r.log.Error("cannot compute next run; schedule cleared", "workflow", w.ID, "err", err)
			return nil
		}
		return &next
	})
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("enqueue due workflows", "err", err)
		}
		return
	}
	if skipped > 0 {
		r.log.Warn("skipped stale scheduled runs", "count", skipped, "grace", r.cfg.MisfireGrace)
	}
	if n > 0 {
		r.log.Info("enqueued scheduled runs", "count", n)
		r.poke()
	}
}

func (r *Runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Runner) claimLoop(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.PollInterval)
	defer ticker.Stop()
	for {
		r.claim(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-r.wake:
		}
	}
}

func (r *Runner) claim(ctx context.Context) {
	free := cap(r.slots) - len(r.slots)
	if free == 0 {
		return
	}

	runs, err := r.store.ClaimQueued(ctx, time.Now(), free)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("claim queued runs", "err", err)
		}
		return
	}

	for _, run := range runs {
		r.slots <- struct{}{}
		r.wg.Add(1)
		go func() {
			defer func() {
				<-r.slots
				r.wg.Done()
				r.poke() // a slot opened; there may be more waiting
			}()
			r.execute(run)
		}()
	}
}

func (r *Runner) reap(ctx context.Context) {
	now := time.Now()
	n, err := r.store.ReapStale(ctx, now.Add(-(r.cfg.RunTimeout + r.cfg.ReapGrace)), now)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("reap stale runs", "err", err)
		}
		return
	}
	if n > 0 {
		r.log.Warn("failed runs abandoned by a dead worker", "count", n)
	}
}

// execute runs one claimed run. It does not take the process context; see Run.
func (r *Runner) execute(run store.ClaimedRun) {
	log := r.log.With("run", run.ID, "workflow", run.WorkflowID, "trigger", run.Trigger, "dryRun", run.DryRun)
	started := time.Now()

	// Own short budget per write, so writes still land after the run's deadline.
	persist := func(fn func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return fn(ctx)
	}
	finish := func(status, message string, output any) {
		err := persist(func(ctx context.Context) error {
			return r.store.FinishRun(ctx, run.ID, status, message, output, time.Now())
		})
		if err != nil {
			log.Error("record run outcome", "err", err)
		}
		log.Info("run finished", "status", status, "tookMs", time.Since(started).Milliseconds(), "error", message)
	}

	defer func() {
		// A bug, but the run must not stay RUNNING because of it.
		if p := recover(); p != nil {
			log.Error("run panicked", "panic", p)
			finish("FAILED", fmt.Sprintf("The worker hit an internal error: %v", p), nil)
		}
	}()

	g, err := graph.Parse([]byte(run.GraphSnapshot))
	if err != nil {
		log.Warn("invalid graph snapshot", "err", err)
		finish("FAILED", "The stored workflow graph is invalid, so it cannot be run.", nil)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.RunTimeout)
	defer cancel()

	var env engine.Env
	if run.DryRun {
		env = dryRunEnv()
	} else {
		env, err = r.liveEnv(ctx, run.UserID)
		if err != nil {
			finish("FAILED", fmt.Sprintf("Could not prepare the run: %v", err), nil)
			return
		}
	}
	env.OnStep = func(outcome engine.StepOutcome) error {
		status := string(outcome.Status)
		if outcome.Status == engine.StepSkipped {
			status = "CANCELED"
		}
		return persist(func(ctx context.Context) error {
			return r.store.RecordStep(ctx, store.Step{
				RunID:      run.ID,
				NodeID:     outcome.NodeID,
				Status:     status,
				ServerSlug: outcome.ServerSlug,
				ToolSlug:   outcome.ToolSlug,
				Input:      outcome.Input,
				Output:     outcome.Output,
				Error:      outcome.Error,
				StartedAt:  outcome.StartedAt,
				FinishedAt: outcome.FinishedAt,
			})
		})
	}

	env.TriggerInput = run.Input
	result := engine.Execute(ctx, g, env)
	finish(string(result.Status), result.Error, result.Output)
}

// liveEnv calls real tools and models. Accounts are looked up once per run,
// so a mid-run disconnect cannot change behaviour between steps.
func (r *Runner) liveEnv(ctx context.Context, userID string) (engine.Env, error) {
	accounts, err := r.store.ConnectedAccounts(ctx, userID)
	if err != nil {
		return engine.Env{}, err
	}

	// Tracked per run: liveEnv is called once per claimed run, so this closes
	// over a fresh counter every time and steps run sequentially within it.
	var tokensUsed int

	// The owner's model is loaded on the first model step, so workflows that
	// only call tools never need a key. Loaded once, like accounts above.
	var (
		model       llm.Model
		modelErr    error
		modelLoaded bool
	)

	return engine.Env{
		CallTool: func(ctx context.Context, call engine.ToolCall) (any, error) {
			account, connected := accounts[call.ServerSlug]
			if !connected {
				return nil, fmt.Errorf("%s is not connected, so %q cannot run. Reconnect it under Integrations.", call.ServerSlug, call.ToolSlug)
			}
			return r.withStepTimeout(ctx, call.ToolSlug, func(ctx context.Context) (any, error) {
				return r.composio.Execute(ctx, composio.ExecuteRequest{
					UserID:             userID,
					ToolSlug:           call.ToolSlug,
					Arguments:          call.Inputs,
					ConnectedAccountID: account,
				})
			})
		},
		CallModel: func(ctx context.Context, call engine.ModelCall) (string, error) {
			if r.cfg.MaxTokensPerRun > 0 && tokensUsed >= r.cfg.MaxTokensPerRun {
				return "", fmt.Errorf(
					"this run has used %d tokens, over the %d-token limit per run, so it was stopped before running another model step",
					tokensUsed, r.cfg.MaxTokensPerRun,
				)
			}

			if !modelLoaded {
				model, modelErr = r.userModel(ctx, userID)
				modelLoaded = true
			}
			if modelErr != nil {
				return "", modelErr
			}

			var tokens int
			out, err := r.withStepTimeout(ctx, "the model step", func(ctx context.Context) (any, error) {
				text, n, err := model.Transform(ctx, call.Instruction, engine.Stringify(call.Input))
				tokens = n
				return text, err
			})
			tokensUsed += tokens
			if err != nil {
				return "", err
			}
			return out.(string), nil
		},
	}, nil
}

// userModel builds a client for the workflow owner's own AI key.
func (r *Runner) userModel(ctx context.Context, userID string) (llm.Model, error) {
	saved, found, err := r.store.ModelKey(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load the AI key: %w", err)
	}
	if !found {
		return nil, errors.New("this step needs an AI model, and no AI key is saved. Add yours under Settings → AI model")
	}
	if r.keys == nil {
		return nil, errors.New("the worker cannot read saved AI keys because MCP_TOKEN_ENCRYPTION_KEY is not set")
	}
	apiKey, err := r.keys.Decrypt(saved.EncryptedAPIKey)
	if err != nil {
		return nil, fmt.Errorf("could not read the saved AI key (%v); save it again under Settings → AI model", err)
	}
	return llm.New(llm.Config{
		Provider: saved.Provider,
		Model:    saved.Model,
		BaseURL:  saved.BaseURL,
		APIKey:   apiKey,
	})
}

// withStepTimeout gives one call StepTimeout and names it if it runs over. A
// whole-run timeout is left for the engine to report.
func (r *Runner) withStepTimeout(ctx context.Context, name string, fn func(context.Context) (any, error)) (any, error) {
	stepCtx, cancel := context.WithTimeout(ctx, r.cfg.StepTimeout)
	defer cancel()

	out, err := fn(stepCtx)
	if err != nil && ctx.Err() == nil && errors.Is(stepCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("%s took longer than %s", name, r.cfg.StepTimeout)
	}
	return out, err
}

// dryRunEnv records what each step would have sent, calling nothing.
func dryRunEnv() engine.Env {
	return engine.Env{
		CallTool: func(_ context.Context, call engine.ToolCall) (any, error) {
			return map[string]any{
				"dryRun":     true,
				"serverSlug": call.ServerSlug,
				"toolSlug":   call.ToolSlug,
				"arguments":  call.Inputs,
			}, nil
		},
		CallModel: func(_ context.Context, call engine.ModelCall) (string, error) {
			return "[dry run] would run the model with: " + call.Instruction, nil
		},
	}
}
