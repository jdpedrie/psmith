# Configuration

Psmith is configured entirely through environment variables. There is no config file. This document lists every variable the code reads, what it controls, and its default.

Per-user settings (provider credentials, embedder config, Langfuse keys, plugin secrets) are not env vars. They live in the database, set through the API, and are encrypted at rest. Env vars configure the process, not the user.

## Server variables (`psmithd`)

| Variable | Default | Required | What it controls |
|---|---|---|---|
| `PSMITH_DSN` | none | yes | Postgres connection string, passed straight to the pool. The server exits if it is empty. |
| `PSMITH_ADDR` | `:8080` | no | HTTP listen address. `host:port` or `:port`. |
| `PSMITH_MASTER_KEY` | none | no (strongly recommended) | base64 of exactly 32 bytes. The AES-256-GCM key for at-rest secret encryption and the seed for the file-URL HMAC signing key. Unset means a no-op cipher and plaintext config, with a loud warning. A malformed value (bad base64 or wrong length) is a hard error. |
| `PSMITH_DEV_AUTOKEY` | none | no | Set to `1` to mint an ephemeral 32-byte key per process. Dev convenience only; data written under it cannot be read after a restart. Ignored when `PSMITH_MASTER_KEY` is set. |
| `PSMITH_PROVIDER_AUTH_BASE` | none | no | Test suites only. Points provider sign-in at a stand-in (`cmd/fake-provider-auth`) instead of OpenRouter and ChatGPT. Never set it on a real server: sign-ins would go to whatever answers at that address. |
| `PSMITH_BOOTSTRAP_ADMIN_USERNAME` | none | no | First-run admin username. Acts only when zero users exist. |
| `PSMITH_BOOTSTRAP_ADMIN_PASSWORD` | none | no | First-run admin password (bcrypt-hashed). Both username and password must be set for bootstrap to fire. |
| `PSMITH_DATA_DIR` | `psmithd-data` (relative to the working directory) | no | Root for file storage. A `files/` subdirectory is created at mode 0700 on boot. |
| `PSMITH_ATTACHMENT_CACHE_MB` | `256` | In-process cache of attachment bytes, in MB. History assembly re-reads every attachment in a conversation on every send; blobs are content-addressed so entries cannot go stale. `0` disables it. |
| `PSMITH_DB_MAX_CONNS` | `25` | Postgres pool size. Every active stream holds a connection through each flush, so concurrent streams rather than cores is the dimension that matters. Ignored when the DSN already carries `pool_max_conns`. |
| `PSMITH_PUBLIC_BASE_URL` | empty | no | Base URL prepended to the signed `/files/{id}` URLs the server hands back. Empty means the client prepends its own base. |
| `PSMITH_PRICE_REFRESH_INTERVAL` | `12h` | no | How often the price refresher compares enabled models' prices with the catalog ([providers](../design/providers.md#the-price-refresher)). A Go duration. `0` turns it off. The server exits on a value that isn't a duration or is negative. |
| `PSMITH_EMBEDDER` | none | no | Name of a server-wide fallback embedder used when a user has no embedder config. Only `openai` is registered (an OpenAI-compatible driver that also covers Ollama-style endpoints). |
| `PSMITH_EMBEDDER_CONFIG` | none | no | JSON config for the fallback embedder named by `PSMITH_EMBEDDER`. Read only when that is set. |
| `PSMITH_DEBUG_GEMINI_REQUEST` | none | no | Any non-empty value dumps the outgoing Gemini request for debugging. |

### Things that look like config but are not

- There is no `PSMITH_CATALOG_REFRESH_INTERVAL`. The model catalog is in-memory and lazy. It fetches models.dev once on first lookup and refreshes only on the admin `RefreshModelCatalog` RPC. There is no periodic refresh.
- There is no log-level variable. The server uses the default structured logger throughout.
- `PSMITH_TZ` appears only in a Dockerfile comment. No code reads it. Timezone for grounding is a per-plugin config field, not an env var.

## Operator CLI variables (`psmith`)

The CLI (`install`, `useradd`) resolves the database in this order: the `-db` flag, then `PSMITH_DSN`, then `DATABASE_URL`, then the local dev default `postgres://clark:clark@localhost:5433/clark?sslmode=disable`.

| Variable | Used by | Notes |
|---|---|---|
| `PSMITH_DSN` | `install`, `useradd` | Primary DSN source after the `-db` flag. |
| `DATABASE_URL` | `install`, `useradd` | Fallback DSN if `PSMITH_DSN` is unset. |
| `PSMITH_MASTER_KEY` | the one-off secret-backfill script | The script refuses to run under an ephemeral dev key. |

## Migration variables (dev loop)

`make migrate-up` and `make migrate-down` pass these to the external `goose` CLI. They are not read by the server or by `psmith install`.

| Variable | Default |
|---|---|
| `GOOSE_DRIVER` | `postgres` |
| `GOOSE_DBSTRING` | `postgres://clark:clark@localhost:5433/clark?sslmode=disable` |
| `GOOSE_MIGRATION_DIR` | `db/migrations` |

## Test variables

The Go test harness uses `pgtestdb`, which clones a fresh database per test. Override the connection with these (defaults match the dev container):

| Variable | Default |
|---|---|
| `PGTESTDB_HOST` | `localhost` |
| `PGTESTDB_PORT` | `5433` |
| `PGTESTDB_USER` | `clark` |
| `PGTESTDB_PASSWORD` | `clark` |
| `PGTESTDB_DB` | `clark` |

## A note on TLS

The server speaks cleartext HTTP/2 (h2c) and does not terminate TLS. There is no TLS-related env var because TLS is a fronting-proxy concern. For any deployment beyond localhost, terminate TLS at a reverse proxy and forward to `PSMITH_ADDR`.
