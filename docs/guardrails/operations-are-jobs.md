# Repeatable operations are automated jobs

**Rule (AGENTS.md non-negotiable 11).** A repeatable operational task is a
job in the system's job runner (a workflow engine, a scheduler, a queue
worker), started on a schedule or by the event that makes it necessary. It is
never a command an operator runs by hand from a runbook.

Random command invocations, and crossed fingers that one does not fail
midway, are exactly what this rule exists to prevent. Work that has to be
remembered will be forgotten.

## The test

Before adding an operator command, or a runbook step that runs one, answer:

1. **Will this run more than once in normal operation?** A refresh, a sync, a
   periodic load, a sweep, a backfill that grows with the data, a rebuild
   after every model change, a redrive, a key rotation, a report on a
   cadence.
2. **Does it run long, page through something, or need to survive a failure
   halfway?** Checkpoints, a state file, a resume flag, a budget, hours of
   work.

If the answer to the first is yes, it is a scheduled job. If only the second
is yes (a true one-off that is long and retryable), it is still a job,
**triggered** rather than scheduled, and the operator command is the trigger.

## What the job gives that a command does not

- **Retries and progress reporting** per step; a crashed worker resumes the
  run, and a closed laptop does not matter.
- **State in the job runner**, not in a checkpoint file on someone's disk.
- **A schedule** for the first run and every incremental run after it, so
  freshness does not depend on anyone remembering.
- **Visibility**: a failure stops the run where it can be seen. A number
  that needs watching goes in [the backlog](../todo.md).
- **One at a time**, by job identity, instead of hoping two operators do not
  start the same command.

## Schedules are staggered

Large scheduled jobs must never start together and flood the database, the
queues, an external endpoint or a paid API.

- **No two heavy schedules share a start time.** Each schedule declares its
  slot in one registry in code that every schedule is created from, with a
  test that fails when two heavy ones overlap.
- **Jitter on every schedule**, so retries and restarts do not line up.
- **An overlapping run is skipped, never queued** behind the one still going.
- **Bounded concurrency inside a run**: a job fans out in bounded batches,
  paces external calls, and holds a budget for anything paid.
- **A schedule that waits for an operator is created paused.**
- **A replaced schedule is retired, not left to fire.**

## The job runner's state is not system state

A fact something else must act on later (a run failed, a walk stopped, a job
finished) is written to the system's own database by the job it happened in,
and read from there. The job runner's history is for running and debugging
that job. Its retention is the easiest setting to lower to save money, and
that option disappears once anything depends on the history.

An expected, handled failure completes its job and is reported in the result.
"Failed" and "timed out" are reserved for the unexpected, so those counts
stay worth investigating.

## What operator commands keep

- One-off **decisions**: create a tenant, set an entitlement, issue a key.
- **Inspection**: show a report, describe a job's last run, dry-run counts.
- **Control of a job**: trigger it now, pause or resume its schedule, cancel
  a run. The command returns once the job is started; the work is the job's.
- Local developer tooling.

## One-off jobs over existing data

A one-off job over data that already exists runs in a place made for such
jobs, not in a permanent service, so the service does not carry the code
forever and the job's credentials can be removed when it is done.
