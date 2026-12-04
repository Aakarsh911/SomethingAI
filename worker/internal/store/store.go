// Package store reads and writes the tables Prisma owns (only Prisma migrates
// them). Inserted rows get gen_random_uuid() ids, since Prisma's cuid()
// default is applied client-side. Every query:
//
//   - runs in exec mode, so the worker works behind a transaction-pooling
//     PgBouncer; enums, JSON and timestamps are therefore cast in SQL.
//   - passes times as UTC text cast to timestamp, matching Prisma's zone-less
//     TIMESTAMP(3) columns whatever the session TimeZone.
package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool *pgxpool.Pool
}

// prismaOnlyParams are DATABASE_URL options that Postgres would reject if pgx
// forwarded them.
var prismaOnlyParams = []string{
	"connection_limit", "pool_timeout", "pgbouncer", "statement_cache_size",
	"socket_timeout", "sslaccept",
}

func Open(ctx context.Context, databaseURL string, maxConns int32) (*Store, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	query := parsed.Query()
	schema := query.Get("schema")
	query.Del("schema")
	for _, name := range prismaOnlyParams {
		query.Del(name)
	}
	parsed.RawQuery = query.Encode()

	config, err := pgxpool.ParseConfig(parsed.String())
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	if schema != "" {
		config.ConnConfig.RuntimeParams["search_path"] = schema
	}
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	if maxConns > 0 {
		config.MaxConns = maxConns
	}

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to Postgres: %w", err)
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

func ts(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.000")
}

/* --------------------------------------------------------------- schedules */

// DueWorkflow is a scheduled workflow whose slot has come up.
type DueWorkflow struct {
	ID       string
	UserID   string
	Trigger  string
	Cron     *string
	Timezone *string
	Graph    string
	Version  int32
	// Stale: missed by more than the grace period, so skip it.
	Stale bool
}

// EnqueueDue turns every due workflow into a QUEUED run and advances its
// nextRunAt in one transaction. FOR UPDATE SKIP LOCKED gives each due row to
// exactly one worker; nextOf computes the following slot (nil clears it). The
// slot advances whether the run passes or fails, and a ONCE workflow is
// switched off in the same update. Slots due before staleBefore are skipped.
func (s *Store) EnqueueDue(
	ctx context.Context,
	now, staleBefore time.Time,
	limit int,
	nextOf func(DueWorkflow) *time.Time,
) (enqueued, skipped int, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()

	rows, err := tx.Query(ctx, `
		SELECT id, "userId", trigger::text, cron, timezone, graph::text, "graphVersion",
			"nextRunAt" < $3::timestamp
		FROM "Workflow"
		WHERE "isEnabled" = true AND "nextRunAt" <= $1::timestamp
		ORDER BY "nextRunAt"
		LIMIT $2
		FOR UPDATE SKIP LOCKED`,
		ts(now), limit, ts(staleBefore),
	)
	if err != nil {
		return 0, 0, err
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DueWorkflow, error) {
		var w DueWorkflow
		err := row.Scan(&w.ID, &w.UserID, &w.Trigger, &w.Cron, &w.Timezone, &w.Graph, &w.Version, &w.Stale)
		return w, err
	})
	if err != nil {
		return 0, 0, err
	}

	for _, w := range due {
		var next *string
		if at := nextOf(w); at != nil {
			formatted := ts(*at)
			next = &formatted
		}

		if w.Stale {
			// Nothing ran, so lastRunAt stays.
			if _, err := tx.Exec(ctx, `
				UPDATE "Workflow"
				SET "nextRunAt" = $2::timestamp,
					"isEnabled" = "isEnabled" AND trigger <> 'ONCE'
				WHERE id = $1`,
				w.ID, next,
			); err != nil {
				return 0, 0, err
			}
			skipped++
			continue
		}

		if _, err := tx.Exec(ctx, `
			UPDATE "Workflow"
			SET "lastRunAt" = $2::timestamp, "nextRunAt" = $3::timestamp,
				"isEnabled" = "isEnabled" AND trigger <> 'ONCE'
			WHERE id = $1`,
			w.ID, ts(now), next,
		); err != nil {
			return 0, 0, err
		}

		// ONCE or SCHEDULE, so run history can tell a one-off from a repeat.
		runTrigger := "SCHEDULE"
		if w.Trigger == "ONCE" {
			runTrigger = "ONCE"
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO "WorkflowRun"
				(id, "workflowId", status, trigger, "graphSnapshot", "graphVersion", "dryRun", "createdAt")
			VALUES (gen_random_uuid()::text, $1, 'QUEUED', $2::"WorkflowTrigger", $3::jsonb, $4, false, $5::timestamp)`,
			w.ID, runTrigger, w.Graph, w.Version, ts(now),
		); err != nil {
			return 0, 0, err
		}
		enqueued++
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return enqueued, skipped, nil
}

/* -------------------------------------------------------------------- runs */

type ClaimedRun struct {
	ID            string
	WorkflowID    string
	UserID        string
	Trigger       string
	GraphSnapshot string
	DryRun        bool
	Input         any
}

// ClaimQueued moves up to limit QUEUED runs to RUNNING and returns them;
// SKIP LOCKED keeps two workers from claiming the same run.
func (s *Store) ClaimQueued(ctx context.Context, now time.Time, limit int) ([]ClaimedRun, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE "WorkflowRun" AS r
		SET status = 'RUNNING', "startedAt" = $1::timestamp
		FROM "Workflow" AS w
		WHERE r."workflowId" = w.id
		  AND r.id IN (
			SELECT id FROM "WorkflowRun"
			WHERE status = 'QUEUED'
			ORDER BY "createdAt"
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		  )
		RETURNING r.id, r."workflowId", w."userId", r.trigger::text, r."graphSnapshot"::text, r."dryRun", r.input::text`,
		ts(now), limit,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ClaimedRun, error) {
		var r ClaimedRun
		var input *string
		err := row.Scan(&r.ID, &r.WorkflowID, &r.UserID, &r.Trigger, &r.GraphSnapshot, &r.DryRun, &input)
		if err != nil {
			return r, err
		}
		r.Input, err = decodeJSON(input)
		return r, err
	})
}

// FinishRun records a run's outcome. Guarded on RUNNING so a run the reaper
// already failed is not resurrected.
func (s *Store) FinishRun(ctx context.Context, runID, status, message string, output any, at time.Time) error {
	encoded, err := encodeJSON(output)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE "WorkflowRun"
		SET status = $2::"RunStatus", error = $3, output = $4::jsonb, "finishedAt" = $5::timestamp
		WHERE id = $1 AND status = 'RUNNING'`,
		runID, status, nullable(message), encoded, ts(at),
	)
	return err
}

// ReapStale fails runs RUNNING since before cutoff, whose worker must have
// died. They are failed, not requeued, so no step is ever sent twice.
func (s *Store) ReapStale(ctx context.Context, cutoff, now time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE "WorkflowRun"
		SET status = 'FAILED',
		    error = 'The worker running this stopped before it finished. It was not retried, so nothing was sent twice.',
		    "finishedAt" = $2::timestamp
		WHERE status = 'RUNNING' AND "startedAt" < $1::timestamp`,
		ts(cutoff), ts(now),
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

type Step struct {
	RunID      string
	NodeID     string
	Status     string
	ServerSlug string
	ToolSlug   string
	Input      any
	Output     any
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
}

// RecordStep appends one attempt at one node (always attempt 1 for now).
func (s *Store) RecordStep(ctx context.Context, step Step) error {
	input, err := encodeJSON(step.Input)
	if err != nil {
		return err
	}
	output, err := encodeJSON(step.Output)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO "WorkflowStepRun"
			(id, "runId", "nodeId", "serverSlug", "toolSlug", status, attempt,
			 input, output, error, "startedAt", "finishedAt", "createdAt")
		VALUES (gen_random_uuid()::text, $1, $2, $3, $4, $5::"RunStatus", 1,
			$6::jsonb, $7::jsonb, $8, $9::timestamp, $10::timestamp, $10::timestamp)`,
		step.RunID, step.NodeID, nullable(step.ServerSlug), nullable(step.ToolSlug), step.Status,
		input, output, nullable(step.Error), ts(step.StartedAt), ts(step.FinishedAt),
	)
	return err
}

/* ------------------------------------------------------------- connections */

// ConnectedAccounts maps each enabled, connected server slug to its Composio
// account id, which may be empty.
func (s *Store) ConnectedAccounts(ctx context.Context, userID string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.slug, COALESCE(c."externalAccountId", '')
		FROM "UserMcpConnection" AS c
		JOIN "McpServer" AS s ON s.id = c."serverId"
		WHERE c."userId" = $1 AND c.status = 'CONNECTED' AND s."isEnabled" = true`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	accounts := map[string]string{}
	for rows.Next() {
		var slug, account string
		if err := rows.Scan(&slug, &account); err != nil {
			return nil, err
		}
		accounts[slug] = account
	}
	return accounts, rows.Err()
}

/* --------------------------------------------------------------- model key */

// ModelKey is a user's saved AI provider key, still encrypted.
type ModelKey struct {
	Provider        string
	Model           string
	BaseURL         string
	EncryptedAPIKey string
}

// ModelKey returns the user's key, or found=false when they have not saved one.
func (s *Store) ModelKey(ctx context.Context, userID string) (key ModelKey, found bool, err error) {
	var baseURL *string
	err = s.pool.QueryRow(ctx, `
		SELECT provider::text, model, "baseUrl", "apiKey"
		FROM "UserModelKey"
		WHERE "userId" = $1`,
		userID,
	).Scan(&key.Provider, &key.Model, &baseURL, &key.EncryptedAPIKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelKey{}, false, nil
	}
	if err != nil {
		return ModelKey{}, false, err
	}
	if baseURL != nil {
		key.BaseURL = *baseURL
	}
	return key, true, nil
}

/* ----------------------------------------------------------------- helpers */

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func decodeJSON(raw *string) (any, error) {
	if raw == nil || *raw == "" || *raw == "null" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(*raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode run input: %w", err)
	}
	return value, nil
}

// encodeJSON renders a value for a jsonb column; nil becomes SQL NULL.
func encodeJSON(value any) (*string, error) {
	if value == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}
	// jsonb rejects NUL, which scraped tool output sometimes contains.
	if bytes.Contains(encoded, []byte(`\u0000`)) {
		encoded, err = json.Marshal(stripNUL(value))
		if err != nil {
			return nil, fmt.Errorf("encode JSON: %w", err)
		}
	}
	text := string(encoded)
	return &text, nil
}

func stripNUL(value any) any {
	switch v := value.(type) {
	case string:
		return strings.ReplaceAll(v, "\x00", "")
	case []any:
		out := make([]any, len(v))
		for i, entry := range v {
			out[i] = stripNUL(entry)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, entry := range v {
			out[strings.ReplaceAll(key, "\x00", "")] = stripNUL(entry)
		}
		return out
	default:
		return v
	}
}
