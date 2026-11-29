-- name: CreateStreamRun :one
INSERT INTO stream_runs (
    id, conversation_id, context_id, parent_message_id,
    provider_id, model_id, status, purpose
) VALUES (
    $1, $2, $3, $4,
    $5, $6, $7, $8
)
RETURNING *;

-- name: GetStreamRunByID :one
SELECT * FROM stream_runs WHERE id = $1;

-- name: ListStreamRunsByConversation :many
SELECT * FROM stream_runs
WHERE conversation_id = $1
ORDER BY started_at DESC;

-- name: ListActiveStreamRunsByUser :many
-- Live runs for every conversation the user owns. Powers the iOS
-- StreamHub's "what's running right now" sweep on app launch /
-- conversations-list refresh: each run gets adopted, so a cold launch
-- into a mid-generation conversation shows live content.
SELECT sr.*
FROM stream_runs sr
JOIN conversations c ON c.id = sr.conversation_id
WHERE c.user_id = $1 AND sr.status = 'running'
ORDER BY sr.started_at DESC;

-- name: ListActiveStreamRunsByConversation :many
-- Live runs for a specific conversation. Used by ConversationViewModel
-- on view entry to detect "there's an in-flight assistant turn the
-- previous view didn't finish receiving" — typically zero rows, at
-- most one or two (a turn + a parallel compaction).
SELECT sr.*
FROM stream_runs sr
JOIN conversations c ON c.id = sr.conversation_id
WHERE c.user_id = $1 AND sr.conversation_id = $2 AND sr.status = 'running'
ORDER BY sr.started_at DESC;

-- name: FinalizeStreamRun :one
-- Sets a terminal status, ended_at, optional result_message_id /
-- result_context_id (compression sets the latter) / error_payload.
UPDATE stream_runs
SET status = $2,
    ended_at = NOW(),
    result_message_id = $3,
    result_context_id = $4,
    error_payload = $5
WHERE id = $1
RETURNING *;

-- name: MarkRunningAsInterrupted :exec
-- Called once on server boot. The upstream sockets died with the process and
-- cannot be resumed; users see a partial assistant message + retry affordance.
UPDATE stream_runs
SET status = 'interrupted',
    ended_at = NOW()
WHERE status = 'running';

-- name: InsertStreamChunk :exec
INSERT INTO stream_chunks (stream_run_id, sequence, chunk_type, payload)
VALUES ($1, $2, $3, $4);

-- name: InsertStreamChunks :exec
-- Batch form, used by the supervisor's flush. This is the hottest write in the
-- system: a long reply is hundreds of chunks, and one round-trip each held a
-- pool connection per flush for no reason, since the caller already has the
-- whole batch in hand.
--
-- UNNEST rather than a generated VALUES list so the statement text is constant
-- and stays in the prepared-statement cache regardless of batch size.
INSERT INTO stream_chunks (stream_run_id, sequence, chunk_type, payload)
SELECT sqlc.arg(stream_run_id), UNNEST(sqlc.arg(sequences)::BIGINT[]),
       UNNEST(sqlc.arg(chunk_types)::TEXT[]), UNNEST(sqlc.arg(payloads)::JSONB[]);

-- name: ListStreamChunks :many
-- Returns persisted chunks for a run, in sequence order, starting at the given
-- sequence cursor. Used to replay missed chunks for late subscribers.
--
-- Bounded on both ends. The upper bound matters most on the live-subscribe
-- path, which reads under the broker lock and only ever uses chunks up to the
-- fanout cursor: without it, a subscriber joining a long run fetched every
-- chunk in the table and threw most of them away, while holding the lock that
-- blocks fan-out to everyone else.
--
-- The limit bounds memory per call rather than per run; callers page. A run is
-- unbounded in principle (a model that streams for ten minutes), so no single
-- read should be allowed to size itself off it.
--
-- Zero means unbounded on BOTH the upper bound and the limit. Go zero values
-- make an omitted field the easy mistake, and the literal readings ("sequence
-- <= 0", "LIMIT 0") both mean no rows — so a caller who forgets would get
-- silence instead of the old behaviour. This cost a test failure to learn.
SELECT stream_run_id, sequence, chunk_type, payload, created_at
FROM stream_chunks
WHERE stream_run_id = @stream_run_id
  AND sequence >= @from_sequence
  AND (@to_sequence::BIGINT = 0 OR sequence <= @to_sequence)
ORDER BY sequence
LIMIT NULLIF(@row_limit::INT, 0);

-- name: MaxStreamChunkSequence :one
-- Returns the highest persisted sequence for a run, or NULL if none persisted.
SELECT COALESCE(MAX(sequence), -1)::BIGINT AS max_sequence
FROM stream_chunks
WHERE stream_run_id = $1;

-- name: GetLatestStreamRunWithPrefixForContext :one
-- Returns the most recent stream_run for a context that recorded prefix
-- hashes (skipping turns that errored before the prefix was assembled).
-- Used by the next SendMessage to compute cache-stable prefix length.
SELECT * FROM stream_runs
WHERE context_id = $1 AND prefix_hashes IS NOT NULL
ORDER BY started_at DESC
LIMIT 1;

-- name: HasRunningStreamForConversation :one
-- True iff the conversation has any stream_run with status='running'. Used by
-- the conversation-lock helper that gates mutating RPCs while a stream is
-- in flight (server-side enforcement of the UI's "disabled while streaming"
-- behavior).
SELECT EXISTS(
    SELECT 1 FROM stream_runs
    WHERE conversation_id = $1 AND status = 'running'
)::BOOLEAN AS has_running;

-- name: SetStreamRunPrefixHashes :exec
-- Records the per-message hashes of the rendered wire-prefix for a run plus
-- the diagnostics computed against the previous turn (NULL on the first
-- turn for a context — no comparison possible).
UPDATE stream_runs
SET prefix_hashes              = $2,
    prefix_length              = $3,
    cache_stable_prefix_length = $4,
    cache_trailing_depth       = $5
WHERE id = $1;

-- name: PruneFinalizedStreamChunks :execrows
-- Deletes stream_chunks belonging to stream_runs that finalized more
-- than $1 ago. Stream chunks are transient — they exist only to feed
-- mid-stream subscribers (and to let late reconnects within the
-- retention window catch up). Once a run is finalized, the assistant
-- message row carries the persisted aggregate; the per-chunk rows
-- become dead weight.
--
-- Uses a CTE rather than a JOIN so the planner picks the indexed
-- (ended_at) scan on stream_runs as the driver. Returns the number of
-- chunk rows pruned so the caller can log a trickle of housekeeping
-- activity (or skip the log entirely on zero-row runs).
WITH eligible AS (
    SELECT id FROM stream_runs
    WHERE ended_at IS NOT NULL
      AND ended_at < NOW() - sqlc.arg(retention)::INTERVAL
)
DELETE FROM stream_chunks
WHERE stream_run_id IN (SELECT id FROM eligible);

-- name: DeleteStreamRunsByContext :exec
-- Rows whose run happened in this context; stream_chunks cascade.
DELETE FROM stream_runs WHERE context_id = $1;

-- name: ClearStreamRunResultContext :exec
-- Compaction runs in OTHER contexts can point at this context as
-- their result; the FK has no ON DELETE action, so null the pointer
-- before the context row goes.
UPDATE stream_runs SET result_context_id = NULL WHERE result_context_id = $1;

-- name: GetStreamRunStartForMessage :one
-- When the run that produced a message started. Scoped by context so
-- the lookup rides stream_runs' context index.
SELECT started_at FROM stream_runs
WHERE context_id = $1 AND result_message_id = $2
ORDER BY started_at DESC
LIMIT 1;
