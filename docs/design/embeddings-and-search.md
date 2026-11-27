# Embeddings and semantic search

Psmith embeds message bodies into vectors so the model can search a user's own history by meaning, not keyword. The motivating case is a long chat that has been compressed: the wire prefix no longer holds the early turns, but the model can call `search_history` and pull back the exact passage it needs. Everything here is opt-in. A user with no embedder configured pays nothing, and the feature is invisible.

Three pieces make it work: a pluggable embedder, a background worker that fills in vectors, and a searcher that the memory plugin calls. They are wired through a per-user resolver so two users can run different embedders on the same server.

## The embedder

`server/embeddings/embeddings.go` mirrors the provider registry. An `Embedder` is anything with three methods: `Embed(ctx, inputs)` returns one vector per input in input order, `Model()` returns a wire-stable identifier, and `Dimensions()` returns the configured vector length. A name-to-constructor registry maps a type string to a builder that takes the user's config JSON. `Register` panics on a duplicate name so a typo fails loudly at startup, and `Build` returns a descriptive error on an unknown type.

The shipped driver is `openai`, in `server/embeddings/openai/openai.go`. It targets any OpenAI-shaped `/v1/embeddings` endpoint and defaults to a local Ollama at `http://localhost:11434/v1` with `nomic-embed-text` at 768 dimensions. The config fields are `base_url`, `model`, `dimensions`, `api_key`, and `timeout`, all optional. An empty API key means no `Authorization` header, which is what Ollama wants. The driver re-sorts the response by index defensively, because some gateways have shipped reordered responses, and it validates that the count and dimension of what came back match what was asked for.

`dimensions` is a statement about the model, not a request to it. The driver does not send a `dimensions` parameter, so the value has to be the length the model returns on its own: 768 for nomic-embed-text and embeddinggemma, 1024 for mxbai-embed-large, 1536 for text-embedding-3-small, 3072 for text-embedding-3-large. Any value from 1 to 8192 is accepted.

We don't trust a driver to check its own output. `embeddings.CheckDimensions` compares every returned vector against `Dimensions()`, and the three callers that act on an embedder's output all run it: the worker before it writes, the searcher before it queries, and the settings test before it reports success. A mismatch is an `ErrDimensionMismatch` whose message names both numbers ("the embedder returned a 1536-dimension vector, but the configured dimension is 768").

The driver name is stable on purpose. Every embedding is stored next to the `Model()` string that produced it, and search filters on that string. Change the registered name and you orphan every existing vector.

## Per-user config

`user_embedder_config` holds one row per user, keyed by `user_id`. The non-secret settings (`base_url`, `model`, `dimensions`, `timeout`) live in a `config` JSONB column; the API key lives in its own encrypted `api_key_encrypted` column, separate so key rotation touches only that column and a plain read needs no decrypt. An `enabled` flag and an empty `type` both mean disabled.

The row is created lazily on first write. A user with no row falls back to the daemon-wide `PSMITH_EMBEDDER`, and when the row exists it wins. `server/embeddersvc` serves the config RPCs: get (returns a sane default on no-row), update (sparse-merge, validates the type, trims a trailing slash off the base URL, encrypts or clears the key, requires base-url plus model, refuses a dimension outside 1 to 8192, invalidates the resolver cache, and clears the vectors the new config can't search), delete, test (builds the embedder and fires one `Embed("ping")` under a 30-second timeout, checks the length of what came back, and returns ok-or-not with a latency inline rather than as an error), stats, and delete-stored-embeddings.

Stats returns three things: how many of the user's messages wait for a vector, how many hold one, and whether the worker is active for this user. Active means what the resolver does: the user has an enabled row, or `PSMITH_EMBEDDER` is set. A user with a disabled row still gets the server default, so with `PSMITH_EMBEDDER` set the flag is true for everyone.

`DeleteStoredEmbeddings` clears every vector on the caller's messages and returns the count. It doesn't touch the config. With the embedder still enabled the worker embeds everything again, which is the point when a user wants a clean re-embed. A user who wants the vectors gone turns the embedder off first, then deletes: a worker batch in flight when the delete runs can still write its rows afterwards, and disabling first leaves nothing in flight.

## The resolver

The worker and the searcher both need "the embedder for this user," repeatedly. A `Resolver` answers that, and caching is its job. `CachingResolver` builds an embedder per user on demand and caches it under a mutex, with the build running outside the lock so a slow or down upstream (Ollama not responding) blocks only the user waiting on it, not everyone. A config change calls `Invalidate(userID)` so the next turn picks up the new settings without a restart. `StaticResolver` returns one embedder for every user and is how the server-wide `PSMITH_EMBEDDER` default and the tests work. The sentinel `ErrNoEmbedderForUser` means "no config or disabled"; the worker treats it as "skip this user for now," not an error.

## The background worker

`server/embeddings/worker.go` polls `messages` for rows that have no vector, groups them by owner, asks the resolver for each owner's embedder, and writes the vectors back. Polling beats a push queue here because a partial index makes the lookup free even on a huge table: once the backlog is drained, the index has zero rows.

A batch defaults to 32 messages. When there is nothing to do the worker sleeps 10 seconds; between back-to-back full batches it sleeps 100 milliseconds to yield CPU. A batch error is logged at warn and the loop continues, so a flaky embedder cannot kill the worker. `RunOnce` is exported for deterministic tests. The unembedded query orders by `user_id`, so same-owner rows are adjacent and a single pass can flush per-owner groups at the boundaries. An `ErrNoEmbedderForUser` from a flush is swallowed silently, because that is the steady state for every opted-out user.

A user whose embedder returns the wrong length is set aside for a minute, the same as a user with no embedder. Every one of their rows fails the same way until they fix the setting, and the query orders by user, so leaving them in the poll would fill each batch with their rows and starve everyone sorted behind them.

The query that finds work skips system framing and empty content: it embeds only `user`, `assistant`, and `context` roles with non-empty bodies. Per-row write failures are logged and retried on the next pass rather than failing the batch.

## The storage invariant

`messages` carries three embedding columns: `embedding vector`, `embedding_model TEXT`, and `embedding_at TIMESTAMPTZ`. A CHECK constraint enforces that all three are null or all three are set, so a half-written embedding is caught loudly at insert time as the write-path bug it is.

A btree on `created_at WHERE embedding IS NULL` is the backlog hot path, and it shrinks to nothing once the worker catches up. There is no index on the vectors themselves. The next section says why.

The `vector` extension has to be installed in the database before migration `00034` runs. `CREATE EXTENSION` is not in the migration, because the migration runner usually lacks the database-level privilege it needs; `psmith install` runs an ensure-vector preflight, and the local-dev setup installs it into `template1` so every cloned test database inherits it. See [installation.md](../operations/installation.md).

## Any dimension, one column

The dimension is a per-user setting. One user runs nomic-embed-text at 768, another runs text-embedding-3-small at 1536, and both store into the same table. Migration `00034` typed the column `vector(768)`, which made every other model unstorable. Migration `00058` drops the type modifier: the column is a plain `vector`, which holds any length up to pgvector's 16000.

We cap the setting at 8192. Nothing in storage forces a lower number, and no embedding model we know of goes higher.

A row's dimension is not recorded. It is derived: `vector_dims(embedding)`. A second column would be one more thing that could disagree with the vector, and the vector is the truth.

### The rule that keeps search correct

pgvector raises an error when asked for the distance between vectors of two lengths. One stray row would fail every search, so two things hold.

All of one user's vectors that search can see share a model and a dimension. Saving a config clears the user's vectors that don't match it on either count, and the worker embeds those rows again. A model that takes a dimension setting keeps its name when the setting changes, which is why matching on the model name alone was not enough.

The search query never compares across dimensions, whatever the table holds. It filters on `embedding_model` and on `vector_dims(m.embedding) = vector_dims($query)`, and it computes the distance inside a `CASE` on that same test. The `WHERE` clause alone would be right in practice, but it leaves the order of evaluation to the planner. `CASE` does not. A worker batch that was in flight during a config change can land a few vectors at the old length after the clear. Search steps around them, and the next save clears them.

### Why there is no ANN index

pgvector's HNSW and IVFFlat indexes need a fixed dimension, so an untyped column can't have a plain one. The way around it is an expression index per size: `USING hnsw ((embedding::vector(1536)) vector_cosine_ops) WHERE vector_dims(embedding) = 1536`, with the query written against the same expression. HNSW on `vector` stops at 2000 dimensions, so 3072 would need the same trick through `halfvec(3072)`, which goes to 4000.

We don't do that. Search is an exact scan of the caller's vectors, for three reasons.

It is fast enough. On the dev container, an exact cosine scan over 50,000 vectors at 1536 dimensions takes about 0.45 seconds. A person's history is smaller than that for years, and `search_history` runs inside a model turn that already takes seconds.

It is exact. The old HNSW index was shared by every user and model, and pgvector filters after the index scan. A search for one user's rows could come back short because the nearest neighbours in the index belonged to someone else. A scan has no recall to lose.

It is one query. Per-size indexes mean one query per size, each with the size written into its SQL, and a fallback for the sizes we didn't index.

If a deployment outgrows the scan, add the expression indexes for the sizes in use and route to a per-size query. Nothing about the storage has to change. This is tracked in [todo.md](../todo.md).

### Migrating

`00058` drops the HNSW index and changes the column type, which rewrites `messages`. Stored 768-dimension vectors survive. Run it with psmithd stopped: a running server has prepared statements that return the old column type, and each connection fails one query before it recovers.

The Down puts `vector(768)` and the HNSW index back. `vector(768)` refuses any other length, so the Down first clears every vector that isn't 768 long, all three columns together.

### Swapping embedders

Change the model, the dimension, or both, and save. The save clears the vectors that no longer match and the worker refills them oldest first. Nothing else is needed: no migration, no restart. The settings test button catches the common mistake, a dimension that isn't the model's, before the worker does.

## The searcher

`server/embeddings/search.go` holds the queries and a resolver, so it can embed a query under whichever embedder the calling user configured. `Search` takes a required `UserID` (there is no cross-user search surface; a nil user is an error), a limit defaulting to 10 and capped at 50, and an optional max-distance cutoff. It trims the query, resolves the embedder, embeds the single query string, checks the vector's length, and runs a cosine-distance ranked lookup filtered to the user, the embedder's model, and the query vector's dimension. Each hit carries the message and context and conversation IDs, the conversation title, the role, the content, the timestamp, and the cosine distance (0 identical, 2 opposite). The distance comes back so a caller can grade hit quality. Rows arrive ascending by distance, so a max-distance cutoff can stop early.

## The memory plugin

`plugins/memory/` exposes the searcher to the model as one tool, `search_history`. It stores nothing of its own. The corpus is the message embeddings the worker already wrote; retrieval is read-only search over them. The tool takes a natural-language `query` and an optional `count` (1 to 25, default 5). A `max_distance` config (default 0.6, tuned for nomic-embed-text) drops weak hits before they reach the model.

By default the plugin skips hits from the caller's active context, because those messages are already in the wire prefix and surfacing them again wastes budget. Retired contexts of the same conversation always come through, which is the whole point: that is the compressed-out content the model is trying to recover. When active-context hits are skipped, the count of skips is reported in the output so the model is not confused by an apparently empty result on a query it expected to match.

The conversations service attaches the searcher and the caller info to the dispatch context right before it calls the tool. If no embedder is configured the searcher is nil, and the tool returns a friendly "search not configured, set PSMITH_EMBEDDER" error rather than panicking. The plugin needs the `tool_use` capability like any other tool provider, and it is one of the shipped plugins in [plugins.md](plugins.md).
