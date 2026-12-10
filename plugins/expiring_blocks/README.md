# expiring_blocks

Turns on the `<expires>` tag for a profile. A reply can then mark text that is
only worth sending back to the model for a few turns. The text stays in the
stored message. It leaves the prompt once it is old enough and dropping it is
cheap.

## How it works

The plugin registers one inline expiring rule and does nothing else. It adds no
prompt text. That is deliberate: the shape of a reply belongs in the profile's
system message, in one place, tag included.

A system message that wants a status block on every reply says so directly:

```
Every reply has this shape:

MESSAGE HEADER
<expires after="2">
Message metadata:
- A
- B
</expires>
Message body
```

`after="2"` means the block is sent back while the two replies after it are the
newest. Add `hidden` to keep the block out of the chat as well:
`<expires after="2" hidden>`.

Without this plugin the tag is ordinary text. It shows as typed and is never
stripped. That is the off switch, and it is why the feature is a plugin: it is
visible in the plugin list, and a profile that doesn't use it pays nothing.

When a block actually leaves the wire is the core's decision, made per send
from the provider's prices and cache kind. On Gemini a block near the end of
the prompt leaves as soon as it expires. On Anthropic it waits for the cache to
lapse. See [`docs/design/expiring-blocks.md`](../../docs/design/expiring-blocks.md).

## Capabilities

| Interface | Why |
|---|---|
| `pluginapi.Configurable` | Two optional defaults. |
| `pluginapi.ExpiringBlockProvider` | The inline rule. |

## Config

| Field | Meaning |
|---|---|
| `default_lifetime` | Lifetime for a tag with no `after`, so a bare `<expires>` works. Blank means the attribute is required and a tag without it stays text. |
| `hidden_by_default` | Hide blocks unless the tag says `hidden="false"`. |

An attribute on the tag always wins over a default.

## Failure modes

- **The model drops the tag.** Nothing expires and nothing breaks. The text is
  an ordinary part of the reply. A long conversation is where this happens, so
  restate the format in the system message, not once in an early turn.
- **A bad `after`.** `after="soon"` or a negative number is not a block, default
  or no default. Guessing a lifetime would delete text nobody marked.
- **Turning the plugin off mid-conversation.** Blocks already stripped come
  back onto the wire, which moves the prefix and costs one cache miss.
- **Two inline rules.** Only the first in pipeline order counts. A child
  profile's settings replace its parent's through the ordinary config merge.
- **Search and export.** They return the stored content, tags and hidden
  blocks included.
