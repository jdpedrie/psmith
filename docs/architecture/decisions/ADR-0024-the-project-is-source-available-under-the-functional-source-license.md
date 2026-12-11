# ADR-0024: The project is source-available under the Functional Source License

**Status:** Accepted · **Date:** 2026-12-10 · **Owner:** John Pedrie

## Context

The repository has been public under the MIT License since 2026-05-02. MIT lets anyone host Psmith as a service or sell the apps. The owner is weighing a paid hosted offering and wants the source to stay public and buildable by anyone without leaving that door open. On 2026-12-10 they said: "relicensed going forward as FSL."

A pass over the repository the same day found three things the old license file didn't account for: `claudesdk/` is a modified copy of `severity1/claude-agent-sdk-go` (MIT) carried without its notice, the provider logos come from LobeHub Icons (MIT) and are other companies' trademarks, and the web client ships the Inter typeface (SIL Open Font License) without its license text.

## Decision

1. From the commit after `ccdb6ef`, the repository is licensed under the Functional Source License 1.1 with Apache 2.0 as the future license (FSL-1.1-ALv2). `LICENSE` holds the text.
2. Anyone may read, build, modify and run Psmith for themselves or their organization. Nobody may offer it, or something substantially similar built from it, to others as a commercial product or service. Each version becomes Apache 2.0 two years after it is published.
3. History is not rewritten. Commits up to and including `ccdb6ef` were published under MIT and stay available under it; the text is kept in `licenses/MIT-pre-2026-12-10.txt`.
4. The name "Psmith" and the app icon are outside the license. A fork uses its own.
5. Third-party material keeps its own license, stated where it lives and listed in `THIRD_PARTY_NOTICES.md`: `claudesdk/LICENSE`, a `LICENSE` beside each copy of the logos, and `OFL.txt` beside the fonts.
6. We call the project source-available, not open source.

## Consequences

- A competitor can still start from `ccdb6ef` under MIT, and would maintain everything after it themselves. With no forks or stars at the time, the practical exposure is small.
- A dependency under the GPL or AGPL can't be added. Permissive and file-level copyleft (MPL) licenses are fine.
- Outside contributions need terms that let the owner keep licensing the whole this way. Until those exist, pull requests aren't accepted.
- `THIRD_PARTY_NOTICES.md` is updated when a dependency or a bundled asset is added or removed.

## Alternatives considered

- **Stay MIT.** Leaves hosting and resale open to anyone.
- **Rewrite history so it was never MIT.** It can't withdraw a grant already made, breaks every commit hash the decision records cite, and misstates the record.
- **BUSL 1.1, Elastic License 2.0, PolyForm Shield.** Each fits less well: a use grant to draft by hand, no conversion to an open license, or less recognition.
- **AGPL.** Open source, and doesn't stop anyone hosting or selling.
