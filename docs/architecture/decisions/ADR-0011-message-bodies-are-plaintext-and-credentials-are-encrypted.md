# ADR-0011: Message bodies are plaintext and credentials are encrypted

**Status:** Accepted · **Date:** 2026-05-05 · **Owner:** John Pedrie

Reconstructed 2026-12-09 from `docs/design/encryption.md`, `docs/design/overview.md`, `server/crypto/`, `server/files/urltoken.go`, `cmd/psmithd/main.go`, the deleted `docs/architecture.md` (at `ba402ee`) and commit `4023462` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

The server does its work on plaintext
([ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md)). The original
`docs/architecture.md` (2026-04-27) lists what needs it: "the stream supervisor
assembling chunks while iOS is backgrounded, plugin pipelines running before/after the
wire, compression invoking another LLM call, history-builder composing prefixes". A
server that stores only ciphertext can do none of those.

Credentials are a different risk. Until 2026-05-05 provider API keys and plugin secrets
sat in plaintext JSONB. Commit `4023462` states the problem: "Anyone with logical DB
access could lift keys directly." A leaked key spends the user's money. A leaked
conversation does not.

## Decision

1. Message bodies are not encrypted, end to end or at rest. `messages.content`,
   thinking, tool calls and titles are plaintext columns in Postgres.
2. Credentials are encrypted at rest in their own `BYTEA` columns: `config_encrypted` on
   `user_model_providers`, `user_plugin_settings`, `profile_plugins`,
   `conversation_plugins` and `user_mcp_servers`, `secret_key_encrypted` on
   `user_langfuse_config`, and `api_key_encrypted` on `user_embedder_config` and
   `user_tts_config`.
3. `server/crypto` is the whole surface. `Cipher` has two methods. `AESGCM` is
   AES-256-GCM with a fresh 12-byte nonce prepended to the ciphertext. There is one
   master key, exactly 32 bytes. There is no per-row key, no per-user key and no
   envelope wrapping.
4. The master key comes from `PSMITH_MASTER_KEY` (base64). `psmith genkey` mints one.
   `PSMITH_DEV_AUTOKEY=1` mints a throwaway key for local work. With neither set,
   `psmithd` logs a warning and runs on `crypto.Nop`, which stores secrets in the clear.
5. Signed file URLs use a sub-key, not the master key. `files.DeriveSigningKey` in
   `server/files/urltoken.go` is an HMAC-SHA256 of the label `psmith.fileurl.v1` under
   the master key. The two keys rotate together.
6. `crypto.Secret` wraps decrypted bytes and prints `[REDACTED]` through `fmt` and JSON,
   so a logged struct does not spill a key.
7. The threat tiers we hold: a leaked database or backup yields no usable credential,
   and a tampered ciphertext fails to open. We do not defend against a compromised host
   (the key is in the process environment), and we do not defend content against
   database access.

## Alternatives considered

- End-to-end encryption of message bodies. The original doc calls it "Architecturally
  incompatible; not pursued". For content no provider may see, the answer in
  [overview.md](../../design/overview.md) is a local model through the OpenAI-compatible
  driver.
- Column encryption of message bodies under the same master key. The original Tier A
  sketch covered `messages.content` and the profile prompts. Commit `4023462` shipped
  credentials only and left bodies deferred. [encryption.md](../../design/encryption.md)
  gives the reason: a key on the same host as the database "buys little" for content.
- Per-user keys derived from the password (Tier B). Deferred until a second user exists.
  It forces a choice between background work and the operator being unable to read data,
  and one user does not need to make it.
- No application encryption, host disk encryption only. This was the posture for the
  first eight days. It lost to the logical-access threat for keys that spend money.

## Consequences

- Compression, embeddings, search and every plugin read message text directly. Anyone
  with the database reads every conversation.
- Losing the master key loses every stored credential. The user re-enters them. Keep the
  key apart from database backups.
- Rows written before the change stay readable: `crypto.ResolveSecret` prefers the
  encrypted column and falls back to the legacy plaintext one.
- With no master key, `DeriveSigningKey` runs over an empty key, so the file-URL signing
  key is a constant anyone can compute. A deployment that serves files must set the key.
- A new secret gets its own encrypted column and goes through `crypto.Cipher`. Nothing
  enforces this for a new table: the checks are `server/crypto/cipher_test.go` for the
  cipher and `server/modelproviders/service_encryption_test.go` for provider rows.
- Profile export strips credentials by a separate rule
  ([ADR-0009](ADR-0009-profiles-inherit-from-a-single-parent.md) covers profiles,
  [profile-sharing.md](../../design/profile-sharing.md) the rule).

## Reversal

Encrypting bodies at rest is the original Tier A sketch: turn the content columns into
`BYTEA`, wrap the store layer, and run a one-shot migration. The doc estimated five days
when added later. The triggers it names are the evidence: the database hosted where disk
encryption cannot be assumed, or backups on unencrypted devices. A second user is the
trigger for Tier B. True end-to-end encryption is not a reversal of this record. It is a
reversal of ADR-0002.
