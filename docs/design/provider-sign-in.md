# Provider sign-in

Two providers let a user connect by signing in instead of pasting a key. OpenRouter hands back an ordinary API key. ChatGPT hands back tokens that spend the usage in a Plus or Pro plan. Both are OAuth with PKCE, and neither needs a client secret.

The server runs the flow. Clients only open a browser and catch a redirect. That keeps the PKCE verifier, the token exchange and the refresh in one place, and it means the web client needs no logic the apps don't have.

## The flow

`StartProviderSignIn` takes a kind (`openrouter` or `chatgpt`) and the redirect URI the client will catch. The server makes the PKCE verifier, `state` and (for ChatGPT) `nonce`, keeps them in memory for ten minutes, and returns a flow id and the URL to open.

`CompleteProviderSignIn` takes the flow id and either the full callback URL or a bare code. The server checks `state`, exchanges the code, and creates the provider row. Passing an existing provider id to Start makes Complete update that row instead, which is how "sign in again" works.

Pending flows live in memory. A psmithd restart mid-sign-in loses them, and the user clicks the button again. That's cheaper than a table for something that lives ten minutes.

## Who catches the redirect

ChatGPT only redirects to `http://127.0.0.1:<port>/auth/callback`. The path is fixed; the port can vary. OpenRouter redirects anywhere, and accepts `localhost` on any port.

| Client | OpenRouter | ChatGPT |
|---|---|---|
| Mac, iOS | Loopback listener in the app | Loopback listener in the app |
| Web, psmithd on this machine | psmithd's own `/auth/callback` | psmithd's own `/auth/callback` on 127.0.0.1 |
| Web, psmithd elsewhere | psmithd's own `/auth/callback` at its public address | Paste the address the browser lands on |

The apps share one listener, `LoopbackCallbackListener` in PsmithKit. It binds 127.0.0.1 on a free port, serves one request, shows a "back to Psmith" page and stops.

The paste path exists because a browser on a laptop can't deliver a 127.0.0.1 redirect to a psmithd on another box. The browser shows a connection error, and the address bar holds the code. Complete accepts that address. OpenRouter has the same escape hatch: with no callback URL it shows the code for copying.

The scheme of psmithd's own callback follows `X-Forwarded-Proto`, so a psmithd behind a TLS-terminating proxy sends the browser back over https. The host is always the request's own.

psmithd's `/auth/callback` completes the flow from `state` alone, without the session cookie. A user who browses to `localhost:8080` has no cookie on `127.0.0.1:8080`, and `state` is already an unguessable handle to a flow that knows its user.

## What gets stored

Both land in an `openai-compatible` provider row, so everything downstream of the driver is unchanged.

OpenRouter stores the returned key as `api_key` under the `openrouter` preset. After sign-in it is an ordinary key provider. Nothing refreshes and nothing expires.

ChatGPT stores `preset_id: "chatgpt"`, the current access token as `api_key`, and an `oauth` block: the issued client id, refresh token, ID token, expiry, granted scopes, and the account's subject and email. The whole config is encrypted like any other.

The `oauth` block never leaves the server. `storeProviderToProto` replaces it with a `ProviderSignIn` message (kind, account email, expiry, whether sign-in is needed again). For ChatGPT it also withholds `api_key`, which is the access token. OpenRouter's `api_key` is an ordinary key and clients see it masked like a pasted one.

## Refresh

A ChatGPT access token lasts an hour. The refresh token lasts thirty days and rotates on every use, so two refreshes racing would burn one of them.

`providerkit.Opener.Build` is the one place a driver gets built, so that's where refresh goes. When the config carries an `oauth` block that expires within five minutes, the opener takes a per-provider lock, re-reads the row (another request may have just refreshed), calls the token endpoint, writes the new tokens back, and builds the driver with the fresh one.

A refresh the provider rejects for good (`invalid_grant` and its cousins) clears the tokens, sets `needs_sign_in`, and fails the send with a message that says to sign in again. A network error fails the send and leaves the tokens alone.

A stream that outlives its token keeps running. The token is checked when the request opens.

## What plan usage can't do

ChatGPT plan requests go to `POST /v1/responses` on the public API with a restricted shape. The `chatgpt` preset's quirks enforce it:

- `store: false` and streaming on every request.
- No `temperature`, `top_p`, `max_output_tokens`, `truncation`, `metadata` or `user`.
- No hosted tools. Function tools (Psmith's plugins) still work.
- No Files API, so attachments go inline.
- Model discovery asks the provider (`GET /v1/models` with the plan token) and keeps only models whose `visibility` is `list`. The answer is not the shape a key gets: it is a `models` array, each entry a `slug` (what a send passes as the model) and a `display_name`. Every other catalog-backed provider lists from the models.dev catalog first; a plan can't, because the catalog offers every OpenAI model and the plan accepts a subset. The catalog still fills in metadata for the models the plan lists.

Plan requests ask for a reasoning summary like any other Responses request (`reasoning.summary: "auto"`). We have not confirmed that plan usage allows it. If it refuses, the driver retries once without the summary, as it does for an unverified organization; see [providers.md](providers.md).

Sampling settings a user has set are dropped for these sends, not rejected. The conversation settings card says so.

Errors come back with `subscription_sharing_*` codes. We translate the three a user can act on: not eligible, usage limit reached (with a link to `chatgpt.com/settings/usage`), and signed out.

## The host id

ChatGPT wants a stable opaque id for the machine that runs the tool. That machine is psmithd, since it holds the tokens and refreshes them. We generate a `urn:uuid:` once and keep it in `server_settings`.

## Disconnecting

Deleting a ChatGPT provider revokes its refresh token first, best effort. If revocation fails we delete anyway and say that the remote side may still list Psmith under connected apps.

## The clients

The web client's routes are in `server/web/seta_signin.go`. It remembers, per flow, the address the user was browsing when the sign-in started, and sends the browser back there after the callback. That address never comes from the request.

The apps go through `ProviderSignInCoordinator` in PsmithKit, reached as `providersViewModel.providerSignIn`. It owns the listener and the two RPC calls and publishes one state: idle, starting, waiting, finishing or failed. The app supplies only how a URL gets opened.

On the Mac that's the default browser. On iOS it's an `ASWebAuthenticationSession`, because the listener lives in the app and Safari proper would background it. The session is given a callback scheme it never sees; the loopback redirect is what completes the flow, and the app dismisses the sheet when the coordinator leaves waiting.

## Testing without the providers

`server/providerauth/authtest` stands in for both providers. `cmd/fake-provider-auth` serves it as a process, and psmithd talks to it when `PSMITH_PROVIDER_AUTH_BASE` is set. Both e2e scripts start it. `POST /control` changes who signs in and how the provider answers (deny, decline plan usage, reject refreshes, short token lifetimes).

A provider signed in against the stand-in is created with the stand-in's API address, so nothing a test signs in ever calls the real API with a made-up token.

## What we don't do

We don't proxy Anthropic or Google subscriptions. Anthropic restricts subscription tokens to Claude Code and claude.ai, and Google has no program at all. The Claude Code and Codex harness drivers stay the route to those plans.

We don't take a ChatGPT sign-in for a hosted, multi-tenant psmithd. OpenAI's open-source terms cover tools a user runs for themselves. A paid or remotely hosted service needs their partner program.
