# ADR-0004: A stream run is a row in stream_runs and its output is sequence-numbered rows in stream_chunks

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from docs/design/streaming.md, docs/architecture.md at commit ba402ee, server/stream, server/streamsvc, db/queries/streams.sql and commits d1f7929, 2136e93 and 409fefa by an agent, from decisions already in force. The owner has not yet read this record.

## Context

The server reads every provider stream to the end whether or not a client is
watching
([ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md)). A
client that comes back mid-turn needs the tokens it missed, in order, with
no duplicates. A client that comes back after the turn needs the same thing.
We have one process and one Postgres
([ADR-0003](ADR-0003-one-go-binary-and-one-postgres.md)).

## Decision

1. `Supervisor.Start` in `server/stream/stream.go` inserts a `stream_runs`
   row with status `running` and a purpose (`assistant_response` or
   `compression`), then starts one goroutine that owns the run.
2. Every chunk gets the next per-run sequence number. `stream_chunks` has
   primary key `(stream_run_id, sequence)`. The sequence is the contract a
   client resumes against.
3. The goroutine buffers chunks and flushes every 50ms or 16 chunks,
   whichever comes first, as one `InsertStreamChunks` statement. It persists
   first, then fans out. A hard crash loses the unflushed buffer. We accept
   that, because the same crash leaves the run `interrupted`.
4. The live tail is an in-process broker: per-run subscriber channels with a
   buffer of 64. A subscriber that falls behind is dropped and resubscribes
   from its last sequence. The broker holds no durable state.
5. `StreamsService.SubscribeStream(stream_run_id, from_sequence)` replays
   rows from the table up to the broker's fan-out cursor, attaches to the
   broker, sends exactly one terminal `StreamRun`, and closes
   (`server/streamsvc/service.go`).
6. When a run ends, the goroutine writes one `messages` row from what it
   accumulated: text, thinking, tool calls, usage and cost. An errored or
   cancelled run still writes its row, with the partial text and the error
   payload.
7. Retry covers opening the stream and ends at the first chunk
   (`server/stream/send_retry.go`). A failure after the first chunk ends the
   run as `errored`.
8. `StartChunkCleanup` deletes the chunks of runs that ended more than one
   hour ago, sweeping every ten minutes. After that the `messages` row is
   the record.
9. At boot, `RecoverInterrupted` marks every `running` row `interrupted`.

## Alternatives considered

- Stream to the requesting connection.
  [streaming.md](../../design/streaming.md) rejects it: the stream is gone
  when the connection drops.
- A workflow engine, and LISTEN/NOTIFY for the live tail. Both lost in
  ADR-0003.
- Retry after a mid-stream failure. `docs/architecture.md` at `ba402ee`
  rules it out because most providers cannot resume a partial generation.
- One insert per chunk. The code did this until 2026-08-11 (commit
  `2136e93`). It took the buffer's memory cost without its benefit: 16
  round trips per flush, each holding a pool connection.
- `payload` as JSONB. Changed to JSON on 2026-08-11 (commit `409fefa`,
  migration `00050`). No query reads into the payload, and JSONB paid for
  parsing on the hottest write path.

## Consequences

- Reconnecting is one call with a cursor, and it is the same call for a
  live run and a finished one.
- Two devices watch the same run.
- The server carries every stream and pays one insert per flush for
  every active run, up to 20 a second each.
- A client that subscribes more than an hour after the end gets the
  terminal event and no chunks. It reads the materialised message instead.
- A subscriber never gets a chunk the table lost to a failed flush, unless
  it was attached live when the chunk went out.
- Forbidden: durable state in the broker, a second writer to
  `stream_chunks`, and gaps or reuse in a run's sequence.
- Held by tests in `server/stream` and `server/streamsvc`, among them
  `TestStart_PersistsChunksMonotonically`,
  `TestSubscribe_AfterCompletion_Replays`,
  `TestSubscribeStream_FromSequenceSkipsPriorChunks`,
  `TestPruneFinalizedStreamChunks_RetentionWindowProtects` and
  `TestRecoverInterrupted`.

## Reversal

Replacing the table with a log service or a broker means rewriting
`server/stream` and `server/streamsvc`. The client contract (run id,
sequence, one terminal event) can stay, so clients do not change. Evidence
that would justify it: chunk writes become the limit on concurrent streams
after batching, or we run more than one server process, which the
in-process broker cannot serve.
