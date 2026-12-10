# ADR-0023: Enabled models' prices follow the catalog

**Status:** Accepted · **Date:** 2026-12-10 · **Owner:** John Pedrie

## Context

An enabled model is a snapshot. `user_models` takes its prices from the
models.dev catalog when the model is turned on and never looks again, unless
someone opens the model's page and presses "Refresh from catalog". Cost is
computed from the row, so a provider's price cut or rise goes unnoticed and
every cost figure after it is wrong by the difference.

The owner asked for two things on 2026-12-10: "Model prices should be
refreshed periodically", and when the price of an active model changes, "a
small in-app noti next app open (dismissable note on home screen)". They
accepted the four defaults in the register (rows 35 to 38) and the board for
the note the same day ("Yes, build it").

## Decision

1. A job inside `psmithd`, the price refresher, runs every 12 hours with
   jitter and compares each enabled catalog model's four prices (input,
   output, cache read, cache write) with the catalog's. Where they differ it
   writes the catalog's prices to the row. It goes through the catalog the
   server already keeps, which re-fetches itself at 12 hours.
   `PSMITH_PRICE_REFRESH_INTERVAL` changes the interval; `0` turns the job
   off.
2. Every enabled model is active. A change to any of them is recorded.
3. A price the user set by hand is left alone. `UpdateUserModel` stamps
   `user_models.pricing_edited_at` when it changes a price, the refresher
   skips a stamped row, and "Refresh from catalog" clears the stamp.
   `metadata_source` can't carry this: it stays `catalog` after an edit.
4. Rows whose source is `manual` or `driver` are never refreshed. The catalog
   has nothing to say about them.
5. A change is a row in `model_price_changes`: the user, the model, the old
   and new prices, when. There is at most one undismissed row per model. A
   second change before the first is dismissed updates that row and keeps its
   original old prices, and a price that returns to where it started removes
   it.
6. The clients show one note per undismissed change on the home screen: the
   chats list on iOS, the conversation list on the Mac, the home page on the
   web. Dismissing is a write to the server, so it clears on every device.
7. A catalog that can't be fetched, or a model the catalog no longer lists,
   changes nothing and is logged. The job's last result is kept in
   `server_settings` under `price_refresh_last_run`.

## Consequences

- Cost figures follow the provider's prices within 12 hours, for turns sent
  after the refresh. Turns already recorded keep the cost they were given.
- The cost forecast and the context meter read the same row and follow.
- A user who wants a fixed price (a negotiated rate, a gateway's markup) sets
  it by hand and it stays.
- A new table, a new column and two new RPCs are immutable names
  ([interfaces](../../plan/interfaces.md)).

## Alternatives considered

- **Refresh on every catalog fetch.** The catalog is fetched lazily, on a
  user's request. A price write as a side effect of opening a settings page
  is the kind of hidden coupling the job rule exists to prevent.
- **Only models used in the last 30 days are active.** It hides a change to
  the model picked next.
- **Overwrite hand-set prices.** It silently undoes a deliberate setting.
- **A push notification.** The owner asked for a note at next app open.
