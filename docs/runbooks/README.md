# Runbooks

One page per procedure a person carries out: a release, a recovery, a
response to an alert. A runbook says who may act, what is true before, the
exact commands in order, what to read after each, and how to back out.

Before writing one, apply
[the test](../guardrails/operations-are-jobs.md#the-test): a procedure that
will run again in normal operation is an automated job, and its runbook is
only how to trigger, pause and read it.

A runbook is distilled from what actually happened. Each rule in it says
what taught it, with the date, so a later reader can judge whether the reason
still holds.

| Runbook | When |
|---|---|
| [Production release](production-release.md) | A change is ready to reach `master` and the owner's deployment |
