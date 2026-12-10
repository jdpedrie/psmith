# ADR-0016: Every row has an owner and nothing is shared

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from `docs/design/auth-and-users.md`, `docs/design/overview.md`, `docs/design/profile-sharing.md`, `server/auth/`, `cmd/psmithd/main.go`, and `docs/architecture.md` as of commit `ba402ee` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Psmith is a personal project with one daily user. The first commit still
shipped users, sessions and a `user_id` on every domain table. The original
`docs/architecture.md` (commit `ba402ee`, 2026-04-27) gives the reason: "Auth
is built in from day one to leave room for multi-user later, even though John
is the only user planned for the foreseeable future." Adding an owner column
to a populated schema later means a backfill and a rewrite of every query.
Adding it on day one costs one column and one `WHERE`.

The same document rules out sharing: "No sharing/visibility in v1". Every user
procures their own provider credentials. [overview.md](../../design/overview.md)
still lists multi-user sharing under "Not yet built".

## Decision

1. Every RPC requires a session. `auth.Interceptor`
   (`server/auth/interceptor.go`) checks `Authorization: Bearer <token>`
   against the `sessions` table and puts the user on the context. There is no
   single-user bypass.
2. The unauthenticated whitelist is two procedures, `AuthService.Login` and
   `AuthService.Probe`, passed by generated constant to `auth.NewInterceptor`
   in `cmd/psmithd/main.go`. Adding a third is a one-line diff there.
3. The non-RPC endpoints and the web client use the same check
   (`auth.AuthenticateBearer`) and the same `sessions` table. We have one auth
   surface.
4. `auth.Bootstrap` (`server/auth/bootstrap.go`) creates an admin from
   `PSMITH_BOOTSTRAP_ADMIN_USERNAME` and `PSMITH_BOOTSTRAP_ADMIN_PASSWORD` when
   the `users` table is empty. There is no sign-up endpoint.
   `AuthService.CreateUser` is admin only, and `psmith useradd` writes the row
   directly.
5. Every user-owned table carries `user_id REFERENCES users(id)`:
   `user_model_providers`, `profiles`, `conversations`, `files` and nine more
   in `db/migrations/`. Handlers read the caller with `auth.MustFromContext`
   and scope every query to that id.
6. No request message names the user it acts for. The id comes from the
   session. The one `user_id` request field is on the admin user-management
   RPCs in `proto/psmith/v1/auth.proto`.
7. A cross-user read returns `NotFound`, not `PermissionDenied`, so an
   endpoint can't be used to probe whether another user's row exists.
8. Nothing is shared between accounts. `ExportProfile` and `ImportProfile`
   (`server/profiles/sharing_export.go`, `sharing_import.go`) move a copy:
   import always creates new rows owned by the caller, and a bundle never
   carries a credential. See [profile-sharing.md](../../design/profile-sharing.md).

## Alternatives considered

- A single-user mode with no auth. The original architecture doc rejects it
  under "Always require auth", with no single-user bypass path, on the
  grounds that 30-day sessions make the friction negligible.
- JWTs in place of opaque session tokens. The same doc: opaque tokens hashed
  in the database give "simpler revocation than JWTs", and a lookup per request
  costs nothing at this scale.
- Shared providers or profiles with a `visibility` column. Deferred in the
  original doc's open threads: "Add when a second user actually exists."
- Server refuses to start with no users and no bootstrap credentials. This was
  the original design. `Bootstrap` now logs a warning and starts, so an
  operator can bring a container up and then run `psmith useradd`.

## Consequences

- A second user works today. They bring their own provider credentials.
- A household can't share one API key. Each account enters its own.
- Every new table that holds user data needs a `user_id`, and every new query
  needs the scope. Nothing enforces this. It is a convention, held by review
  and by wrong-owner cases in the service tests under `server/`. No test
  enumerates the tables or the handlers.
- The admin check lives in the user-management handlers, not the interceptor,
  because every other RPC is open to any signed-in user.

## Reversal

Sharing does not undo ownership. It adds to it: a visibility column or an ACL
table, and a second branch in every ownership check. That is a new ADR. What
justifies it is a second real user who needs the first user's providers or
profiles. Removing auth altogether would mean deleting the interceptor and
trusting the network, and we see no evidence that would justify it.
