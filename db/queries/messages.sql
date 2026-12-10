-- name: CreateMessage :one
INSERT INTO messages (
    id, context_id, parent_id, role, content,
    raw_content, thinking, thinking_provider_type, thinking_rendered_text,
    provider_id, model_id, message_headers, message_trailers
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7, $8, $9,
    $10, $11, $12, $13
)
RETURNING *;

-- name: CreateWelcomeMessage :one
-- Insert the profile's snapshot welcome message at conversation-create
-- time. Role is hard-coded to 'assistant' (the welcome is a greeting,
-- not a system instruction) and is_welcome is set so clients can
-- gate a fake-stream reveal animation on first open.
INSERT INTO messages (
    id, context_id, parent_id, role, content, is_welcome
) VALUES (
    $1, $2, $3, 'assistant', $4, TRUE
)
RETURNING *;

-- name: CreateAssistantMessageWithUsage :one
-- Used by the stream supervisor at materialization. Allows the assistant turn
-- (or the compression_summary record) to be inserted with usage + cost
-- columns populated atomically. error_payload is set when the stream
-- terminated in an errored/cancelled state — captures the failure inline so
-- the UI can render the message as a first-class errored history entry.
-- thinking_duration_ms records the elapsed time (ms) between the first and
-- last thinking_delta chunk seen on the run; NULL when the assistant didn't
-- reason at all.
INSERT INTO messages (
    id, context_id, parent_id, role, content,
    raw_content, thinking, thinking_provider_type, thinking_rendered_text,
    thinking_duration_ms,
    provider_id, model_id,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
    reasoning_tokens, provider_usage_raw,
    input_cost_usd, output_cost_usd, cache_read_cost_usd, cache_write_cost_usd,
    tool_cost_usd, total_cost_usd,
    error_payload,
    explicit_cache_attached,
    tool_calls,
    finish_reason,
    persona,
    persona_index,
    harness_handle
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7, $8, $9,
    $10,
    $11, $12,
    $13, $14, $15, $16,
    $17, $18,
    $19, $20, $21, $22,
    $23, $24,
    $25,
    $26,
    $27,
    $28,
    $29,
    $30,
    $31
)
RETURNING *;

-- name: GetMessageByID :one
SELECT * FROM messages WHERE id = $1;

-- name: ListMessagesByContext :many
SELECT * FROM messages
WHERE context_id = @context_id
ORDER BY created_at, id
LIMIT NULLIF(@row_limit::INT, 0);

-- name: GetContextRoleMessageInContext :one
-- Returns the (single) role=context message in a Context. Each Context has at
-- most one such message; APPEND-mode compression reads it to chain forward.
SELECT * FROM messages
WHERE context_id = $1 AND role = 'context'
ORDER BY created_at
LIMIT 1;

-- name: UpdateMessageContentRole :one
-- In-place edit. content is always set; role is COALESCE'd so the caller can
-- pass NULL to leave it unchanged. edited_at = NOW() unconditionally.
-- sqlc.narg lets the role param be nullable (sqlc otherwise infers
-- non-nullable from the column type).
UPDATE messages
SET content   = $2,
    role      = COALESCE(sqlc.narg('role'), role),
    edited_at = NOW()
WHERE id = $1
RETURNING *;

-- name: ReparentChildren :exec
-- Promotes every direct child of $1 to point at $2 (which may be NULL — that
-- makes them roots in the context). Used by DeleteMessage(cascade=false) just
-- before the DELETE, so the FK's ON DELETE CASCADE has nothing to find.
UPDATE messages
SET parent_id = $2
WHERE parent_id = $1;

-- name: DeleteMessageByID :exec
-- The cascade=true path. With ON DELETE CASCADE on parent_id (migration 00006),
-- this single DELETE removes the descendant subtree too.
DELETE FROM messages WHERE id = $1;

-- name: HasCompressionSummaryInContext :one
-- True iff the context contains at least one role=compression_summary row that
-- did NOT fail (error_payload IS NULL). SendMessage / Compact use this as a
-- precondition: a clean pending summary must be promoted
-- (PromoteCompactionToNewContext) or deleted (DeleteMessage) before more turns
-- can land. Errored compression_summary rows are first-class history entries
-- the user can review; they do not gate the conversation — the user retries
-- by either deleting the failed summary or kicking off a fresh compaction.
-- A summary that already started a new context (a context whose parent is
-- this one) isn't pending: switching back to the old context must not hold
-- it hostage to a review that's done.
SELECT (
    EXISTS(
        SELECT 1 FROM messages
        WHERE context_id = $1
          AND role = 'compression_summary'
          AND error_payload IS NULL
    )
    AND NOT EXISTS(
        SELECT 1 FROM contexts WHERE parent_context_id = $1
    )
)::BOOLEAN AS has_summary;

-- name: GetCompressionSummaryInContext :one
-- Returns the (single) compression_summary message in a context, if any. Used
-- by PromoteCompactionToNewContext to read the (possibly user-edited) content
-- and seed the new context's role=context message.
SELECT * FROM messages
WHERE context_id = $1 AND role = 'compression_summary'
ORDER BY created_at DESC
LIMIT 1;

-- name: GetContextLeafMessage :one
-- Returns the leaf of a context's message tree: the message that no other
-- message in the same context references as a parent. When the context has
-- multiple dangling branches (shouldn't happen in normal use), returns the
-- one with the greatest id (most recently created per UUIDv7 monotonicity).
-- Returns no rows when the context is truly empty.
-- NOT EXISTS rather than NOT IN: the planner runs this as an anti-join
-- probing the messages_parent index per candidate row, where NOT IN
-- materialized the full distinct-parent set on every call (and carries
-- NULL-semantics traps besides).
SELECT * FROM messages m
WHERE m.context_id = $1
  AND NOT EXISTS (
    SELECT 1 FROM messages c
    WHERE c.parent_id = m.id
  )
ORDER BY m.id DESC
LIMIT 1;

-- name: ListMessageAncestorChain :many
-- Walks parent_id from the leaf back to the root, returning rows root-first.
-- sibling_count: number of OTHER messages sharing this row's parent — i.e.
-- branches forking off the same parent. The UI uses it to render fork
-- indicators alongside the linear chain.
WITH RECURSIVE chain AS (
    SELECT messages.*, 0 AS depth
    FROM messages
    WHERE messages.id = $1
    UNION ALL
    SELECT m.*, c.depth + 1
    FROM messages m
    INNER JOIN chain c ON m.id = c.parent_id
)
SELECT chain.id, chain.context_id, chain.parent_id, chain.role, chain.content,
       chain.raw_content, chain.thinking, chain.thinking_provider_type, chain.thinking_rendered_text,
       chain.thinking_duration_ms,
       chain.provider_id, chain.model_id,
       chain.input_tokens, chain.output_tokens, chain.cache_read_tokens, chain.cache_write_tokens,
       chain.reasoning_tokens, chain.provider_usage_raw,
       chain.input_cost_usd, chain.output_cost_usd, chain.cache_read_cost_usd, chain.cache_write_cost_usd,
       chain.tool_cost_usd,
       chain.total_cost_usd,
       chain.error_payload,
       chain.tool_calls,
       chain.finish_reason,
       chain.created_at,
       chain.edited_at,
       chain.persona,
       chain.persona_index,
       chain.harness_handle,
       (
           SELECT COUNT(*)::INT FROM messages m
           WHERE m.id <> chain.id
             AND (
                 (chain.parent_id IS NOT NULL AND m.parent_id = chain.parent_id)
                 OR (chain.parent_id IS NULL AND m.context_id = chain.context_id AND m.parent_id IS NULL)
             )
       )::INT AS sibling_count
FROM chain
ORDER BY depth DESC;

-- name: SetMessageEmbedding :exec
-- Worker writes the embedding triple. Idempotent: the CHECK constraint
-- enforces all-three-or-none on every row already, so calling with the
-- same triple over and over is fine.
UPDATE messages
SET embedding       = $2,
    embedding_model = $3,
    embedding_at    = $4
WHERE id = $1;

-- name: ClearMessageEmbedding :exec
-- Reset the triple when a model swap orphans the existing vector.
-- Backfill picks the row up via ListUnembeddedMessages on the next
-- pass. CHECK invariant still holds (all three back to NULL).
UPDATE messages
SET embedding       = NULL,
    embedding_model = NULL,
    embedding_at    = NULL
WHERE id = $1;

-- name: ClearUserEmbeddingsNotMatching :execrows
-- Drops a user's vectors that the given model and dimension can't search:
-- vectors from another model live in another space, and pgvector errors on
-- a distance between two lengths. Clearing them hands every row back to
-- the backfill worker, which embeds it again under the current settings.
UPDATE messages m
SET embedding       = NULL,
    embedding_model = NULL,
    embedding_at    = NULL
FROM contexts ctx
JOIN conversations c ON c.id = ctx.conversation_id
WHERE ctx.id = m.context_id
  AND c.user_id = sqlc.arg(user_id)
  AND m.embedding IS NOT NULL
  AND (m.embedding_model <> sqlc.arg(model)::TEXT
       OR vector_dims(m.embedding) <> sqlc.arg(dimensions)::INT);

-- name: ClearUserEmbeddings :execrows
-- Drops every stored vector on a user's messages. All three columns go
-- together: messages_embedding_triple_invariant refuses a partial clear.
UPDATE messages m
SET embedding       = NULL,
    embedding_model = NULL,
    embedding_at    = NULL
FROM contexts ctx
JOIN conversations c ON c.id = ctx.conversation_id
WHERE ctx.id = m.context_id
  AND c.user_id = sqlc.arg(user_id)
  AND m.embedding IS NOT NULL;

-- name: ListUnembeddedMessages :many
-- Backfill worker's hot path. Skips system messages (framing, not
-- searchable content) and zero-length rows (nothing to embed). Ordered
-- by user_id (so the worker can group within a batch and dispatch one
-- embedder call per user) then oldest-first within the user — partial
-- backfill makes monotonic progress against `created_at` and the
-- "embedded up to YYYY-MM-DD" chip stays accurate.
--
-- The skip lists are the worker's: users with no embedder, and messages
-- an embedder refused. Without them the same rows fill every batch and
-- nothing behind them is ever reached.
SELECT m.id, m.content, c.user_id
FROM messages m
JOIN contexts ctx ON ctx.id = m.context_id
JOIN conversations c ON c.id = ctx.conversation_id
WHERE m.embedding IS NULL
  AND m.role IN ('user', 'assistant', 'context')
  AND m.content <> ''
  AND NOT (c.user_id = ANY(COALESCE(sqlc.arg(skip_users)::UUID[], '{}')))
  AND NOT (m.id = ANY(COALESCE(sqlc.arg(skip_messages)::UUID[], '{}')))
ORDER BY c.user_id, m.created_at ASC
LIMIT sqlc.arg(max_rows);

-- name: CountUnembeddedMessages :one
-- Drives the "X / Y embedded" progress chip in the settings UI.
-- Cheap even on millions of rows because the partial
-- messages_unembedded_created_at index is exactly this predicate.
-- Scoped to a user so the chip means "MY unembedded messages."
SELECT COUNT(*)::INT FROM messages m
JOIN contexts ctx ON ctx.id = m.context_id
JOIN conversations c ON c.id = ctx.conversation_id
WHERE m.embedding IS NULL
  AND m.role IN ('user', 'assistant', 'context')
  AND m.content <> ''
  AND c.user_id = $1;

-- name: CountEmbeddedMessages :one
-- A user's messages that hold a stored vector, whichever model and
-- dimension produced it.
SELECT COUNT(*)::INT FROM messages m
JOIN contexts ctx ON ctx.id = m.context_id
JOIN conversations c ON c.id = ctx.conversation_id
WHERE m.embedding IS NOT NULL
  AND c.user_id = $1;

-- name: ListMessagesEmbeddedUnderDifferentModel :many
-- When the user swaps embedders (different Model() than what's on
-- existing rows), backfill re-embeds. Returns the rows that need
-- re-embedding under the new model. Like ListUnembeddedMessages but
-- the predicate is "wrong model" rather than "no embedding."
SELECT id, content
FROM messages
WHERE embedding IS NOT NULL
  AND embedding_model <> $1
  AND role IN ('user', 'assistant', 'context')
  AND content <> ''
ORDER BY created_at ASC
LIMIT $2;

-- name: SearchMessagesByEmbedding :many
-- Cosine-distance ranked search. Restricts to messages owned by the
-- caller (via the context→conversation→user chain) and to rows
-- embedded under the same model as the query vector — mixing models
-- would compare vectors from different spaces and yield garbage.
--
-- Returns m.context_id alongside m.id so the memory plugin can drop
-- hits that are still in the wire prefix. A conversation is a
-- SEQUENCE of contexts: when compression fires, the old context is
-- retired and a new one becomes active. The wire prefix is only ever
-- built from the active context, so messages from old contexts —
-- even in the SAME conversation as the caller — are exactly the
-- "no longer in scope" content the memory plugin should surface.
--
-- `<=>` is pgvector's cosine-distance operator: 0 = identical
-- direction, 2 = opposite. Smaller is better. We surface the raw
-- distance so callers can threshold ("only return matches under 0.4").
--
--
-- The column holds vectors of any length and `<=>` errors on two different
-- lengths, so the distance sits inside a CASE on the row's dimension. A
-- WHERE clause alone would leave the order of evaluation to the planner;
-- CASE does not. A row of another dimension can't be reached by the query
-- at all, whatever its embedding_model says.
--
-- This is an exact scan of the caller's vectors, with no ANN index: see
-- docs/design/embeddings-and-search.md.
SELECT m.id,
       m.context_id,
       m.parent_id,
       m.role,
       m.content,
       m.created_at,
       ctx.conversation_id,
       c.title AS conversation_title,
       (CASE WHEN vector_dims(m.embedding) = vector_dims(sqlc.arg(embedding)::vector)
             THEN m.embedding <=> sqlc.arg(embedding)::vector
        END)::FLOAT8 AS distance
FROM messages m
JOIN contexts ctx ON ctx.id = m.context_id
JOIN conversations c ON c.id = ctx.conversation_id
WHERE c.user_id = sqlc.arg(user_id)
  AND m.embedding_model = sqlc.arg(embedding_model)::TEXT
  AND m.embedding IS NOT NULL
  AND vector_dims(m.embedding) = vector_dims(sqlc.arg(embedding)::vector)
ORDER BY distance
LIMIT sqlc.arg(max_rows);

-- name: ListMessageTreeStructure :many
-- Skeleton rows for the branch switcher: the tree SHAPE without
-- content. Selecting only these columns keeps TOASTed message bodies
-- entirely unread.
--
-- Bounded, but NOT paginated. A caller needs the whole tree to draw the branch
-- switcher: half a tree is not a smaller tree, it is a tree with the wrong
-- shape, and a fork whose sibling fell off the page renders as no fork at all.
-- So the limit exists to bound memory, and the handler reports truncation
-- rather than silently serving a lie. Zero means unbounded, matching every
-- other row_limit in this file.
SELECT id, context_id, parent_id, role, created_at
FROM messages
WHERE context_id = @context_id
ORDER BY created_at ASC, id ASC
LIMIT NULLIF(@row_limit::INT, 0);

-- name: ListMessageChainForHistory :many
-- The ancestor chain of a leaf as FULL message rows (message_headers /
-- message_trailers included — the wire envelope needs them), returned
-- root-first. History assembly runs on every send and every token
-- count; this is O(chain) where ListMessagesByContext is O(context),
-- and forked contexts carry dead branches the chain never touches.
WITH RECURSIVE chain AS (
    SELECT m.id, m.parent_id, 0 AS depth
    FROM messages m
    WHERE m.id = $1
    UNION ALL
    SELECT p.id, p.parent_id, chain.depth + 1
    FROM messages p
    JOIN chain ON chain.parent_id = p.id
)
SELECT sqlc.embed(messages)
FROM messages
JOIN chain ON chain.id = messages.id
ORDER BY chain.depth DESC;

-- name: GetLatestMessageID :one
-- The chronological tip of a context — resolveParent's fallback when
-- no cursor is tracked. Only the id is needed; the previous
-- implementation listed the ENTIRE context (embeddings included) to
-- take the last element.
SELECT id FROM messages
WHERE context_id = $1
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: CountAssistantMessagesCapped :one
-- Capped at 2: the auto-title hook only distinguishes "exactly one
-- assistant turn exists" from everything else, and it fires on EVERY
-- assistant materialization — a full-context list per turn just to
-- count was the cost.
SELECT COUNT(*) FROM (
    SELECT 1 FROM messages
    WHERE context_id = $1 AND role = 'assistant'
    LIMIT 2
) capped;

-- name: ListContextLeafIDs :many
-- Ids of childless messages in a context, capped at 2 — history
-- assembly only needs "none / exactly one / ambiguous" to preserve
-- its leafless-Build contract without listing the whole context.
SELECT m.id FROM messages m
WHERE m.context_id = $1
  AND NOT EXISTS (SELECT 1 FROM messages c WHERE c.parent_id = m.id)
ORDER BY m.id DESC
LIMIT 2;

-- name: GetLatestAssistantMessage :one
-- Newest assistant turn in a context — the transcript seed for
-- client-invoked title generation (GenerateConversationTitle).
SELECT * FROM messages
WHERE context_id = $1 AND role = 'assistant'
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: SetMessagePersonaForTest :one
-- Test-only: stamps speaker attribution on an existing row. Production writes
-- these columns at materialization via CreateAssistantMessageWithUsage.
UPDATE messages SET persona = $2, persona_index = $3 WHERE id = $1 RETURNING *;

-- name: NearestHarnessHandle :one
-- The handle for the branch ending at $1: walk parent_id upward and return
-- the first ancestor that has one.
--
-- The walk is what makes forking work. Two branches off the same parent each
-- find their own nearest handle and neither can see the other's, so the
-- harness state follows the message tree without any extra bookkeeping.
--
-- Returns no rows on a branch that has never spoken to a harness, which is
-- the normal "start a session" signal.
WITH RECURSIVE chain AS (
    SELECT messages.id, messages.parent_id, messages.harness_handle
    FROM messages
    WHERE messages.id = $1
    UNION ALL
    SELECT m.id, m.parent_id, m.harness_handle
    FROM messages m
    INNER JOIN chain c ON m.id = c.parent_id
)
SELECT harness_handle FROM chain
WHERE harness_handle IS NOT NULL
LIMIT 1;

-- ConversationHarnessProvider returns the provider that owns this
-- conversation's harness session, or NULL if it has never had one.
--
-- Conversation-scoped rather than branch-scoped on purpose. A handle is
-- branch-scoped because forking is per-branch, but WHICH harness a
-- conversation belongs to is a property of the whole thing: there is no
-- coherent conversation where one branch is Codex and another is Claude Code.
-- name: ConversationHarnessProvider :one
SELECT m.provider_id
FROM messages m
INNER JOIN contexts c ON c.id = m.context_id
WHERE c.conversation_id = $1
  AND m.harness_handle IS NOT NULL
ORDER BY m.created_at DESC
LIMIT 1;

-- ConversationHasNonHarnessAssistant reports whether this conversation holds
-- any successful assistant turn that did NOT come from a harness. If it does,
-- a harness cannot take it over: the harness's transcript would begin at the
-- switch, and every turn before it would be invisible to the model while
-- staying visible to the user.
--
-- Errored turns don't count. They are not history a harness would be missing.
-- name: ConversationHasNonHarnessAssistant :one
SELECT EXISTS (
    SELECT 1
    FROM messages m
    INNER JOIN contexts c ON c.id = m.context_id
    WHERE c.conversation_id = $1
      AND m.role = 'assistant'
      AND m.harness_handle IS NULL
      AND m.error_payload IS NULL
);

-- name: ListMessageChainForForecast :many
-- The ancestor chain of a leaf, root-first, as the few columns the cost
-- forecast reads: usage, model, timing, and the content LENGTH rather
-- than the content, so message bodies stay unread.
WITH RECURSIVE chain AS (
    SELECT m.id, m.parent_id, 0 AS depth
    FROM messages m
    WHERE m.id = $1
    UNION ALL
    SELECT p.id, p.parent_id, chain.depth + 1
    FROM messages p
    JOIN chain ON chain.parent_id = p.id
)
SELECT m.id, m.role, m.provider_id, m.model_id,
       m.input_tokens, m.output_tokens, m.cache_read_tokens, m.cache_write_tokens,
       m.created_at,
       (m.tool_calls IS NOT NULL)::BOOLEAN AS has_tool_calls,
       char_length(m.content)::INT AS content_chars
FROM messages m
JOIN chain ON chain.id = m.id
ORDER BY chain.depth DESC;

-- name: SetMessagesBlocksStrippedAge :exec
-- Records a strip decision for several messages at once: ids[i] gets
-- ages[i]. See docs/design/expiring-blocks.md.
UPDATE messages m
SET blocks_stripped_age = v.age
FROM (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(ages)::int[]) AS age) v
WHERE m.id = v.id;
