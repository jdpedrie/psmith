# Third-party notices

Psmith is licensed under the Functional Source License in [`LICENSE`](LICENSE). That license covers the work of this repository's author. The material below belongs to others and stays under its own terms.

## Code and assets kept in this repository

| What | Where | From | License |
|---|---|---|---|
| Claude Agent SDK for Go, modified | `claudesdk/` | [severity1/claude-agent-sdk-go](https://github.com/severity1/claude-agent-sdk-go), Copyright (c) 2025 John Reilly Pospos | MIT, in `claudesdk/LICENSE` |
| Provider logo artwork | `clients/PsmithSwift/Sources/PsmithUI/Resources/Logos/`, `server/web/assets/logos/` | [LobeHub Icons](https://github.com/lobehub/lobe-icons), Copyright (c) 2023 LobeHub | MIT, in a `LICENSE` file in each directory |
| Inter typeface | `server/web/assets/fonts/` | [rsms/inter](https://github.com/rsms/inter), Copyright (c) 2016 The Inter Project Authors | SIL Open Font License 1.1, in `server/web/assets/fonts/OFL.txt` |
| htmx 2.0.10 | `server/web/assets/htmx.min.js` | [bigskysoftware/htmx](https://github.com/bigskysoftware/htmx) | Zero-Clause BSD |

## Trademarks

The provider logos and names (Anthropic, OpenAI, Google, and the others) are trademarks of their owners. They appear only to identify the provider a user has configured. Nothing here grants a right to use them, and this project is not affiliated with or endorsed by any of them.

"Psmith" and the Psmith app icon are not licensed under the Functional Source License. A fork must use its own name and icon.

## Go modules linked into the server

The version is the one in `go.mod` when this file was written (2026-12-10).

| Module | Version | License |
|---|---|---|
| `connectrpc.com/connect` | v1.19.2 | Apache-2.0 |
| `github.com/a-h/templ` | v0.3.1020 | MIT |
| `github.com/anthropics/anthropic-sdk-go` | v1.56.0 | MIT |
| `github.com/aymerick/douceur` | v0.2.0 | MIT |
| `github.com/bahlo/generic-list-go` | v0.2.0 | BSD-3-Clause |
| `github.com/buger/jsonparser` | v1.1.2 | MIT |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause |
| `github.com/gorilla/css` | v1.0.1 | BSD-3-Clause |
| `github.com/invopop/jsonschema` | v0.14.0 | MIT |
| `github.com/jackc/pgpassfile` | v1.0.0 | MIT |
| `github.com/jackc/pgservicefile` | v0.0.0-20240606120523-5a60cdf6a761 | MIT |
| `github.com/jackc/pgx/v5` | v5.9.2 | MIT |
| `github.com/jackc/puddle/v2` | v2.2.2 | MIT |
| `github.com/mfridman/interpolate` | v0.0.2 | MIT |
| `github.com/microcosm-cc/bluemonday` | v1.0.27 | BSD-3-Clause |
| `github.com/openai/openai-go` | v1.12.0 | Apache-2.0 |
| `github.com/pb33f/ordered-map/v2` | v2.3.1 | Apache-2.0 |
| `github.com/pgvector/pgvector-go` | v0.4.0 | MIT |
| `github.com/pressly/goose/v3` | v3.22.1 | MIT |
| `github.com/sethvargo/go-retry` | v0.3.0 | Apache-2.0 |
| `github.com/standard-webhooks/standard-webhooks/libraries` | v0.0.1 | MIT |
| `github.com/tidwall/gjson` | v1.18.0 | MIT |
| `github.com/tidwall/match` | v1.1.1 | MIT |
| `github.com/tidwall/pretty` | v1.2.1 | MIT |
| `github.com/tidwall/sjson` | v1.2.5 | MIT |
| `github.com/yuin/goldmark` | v1.8.2 | MIT |
| `go.uber.org/multierr` | v1.11.0 | MIT |
| `go.yaml.in/yaml/v4` | v4.0.0-rc.2 | Apache-2.0 |
| `golang.org/x/crypto` | v0.50.0 | BSD-3-Clause |
| `golang.org/x/net` | v0.53.0 | BSD-3-Clause |
| `golang.org/x/sync` | v0.20.0 | BSD-3-Clause |
| `golang.org/x/sys` | v0.43.0 | BSD-3-Clause |
| `golang.org/x/term` | v0.42.0 | BSD-3-Clause |
| `golang.org/x/text` | v0.36.0 | BSD-3-Clause |
| `google.golang.org/protobuf` | v1.36.11 | BSD-3-Clause |

## Swift packages linked into the apps

| Package | License |
|---|---|
| [NetworkImage](https://github.com/gonzalezreal/NetworkImage) | MIT |
| [connect-swift](https://github.com/connectrpc/connect-swift.git) | Apache-2.0 |
| [swift-atomics](https://github.com/apple/swift-atomics.git) | Apache-2.0 |
| [swift-cmark](https://github.com/swiftlang/swift-cmark) | MIT |
| [swift-collections](https://github.com/apple/swift-collections.git) | Apache-2.0 |
| [swift-markdown-ui](https://github.com/gonzalezreal/swift-markdown-ui.git) | MIT |
| [swift-nio](https://github.com/apple/swift-nio.git) | Apache-2.0 |
| [swift-nio-http2](https://github.com/apple/swift-nio-http2.git) | Apache-2.0 |
| [swift-nio-ssl](https://github.com/apple/swift-nio-ssl.git) | Apache-2.0 |
| [swift-protobuf](https://github.com/apple/swift-protobuf.git) | Apache-2.0 |
| [swift-system](https://github.com/apple/swift-system.git) | Apache-2.0 |

Used by test targets only, not shipped in an app: [swift-custom-dump](https://github.com/pointfreeco/swift-custom-dump) (MIT), [swift-snapshot-testing](https://github.com/pointfreeco/swift-snapshot-testing) (MIT), [swift-syntax](https://github.com/swiftlang/swift-syntax) (Apache-2.0), [xctest-dynamic-overlay](https://github.com/pointfreeco/xctest-dynamic-overlay) (MIT).

Each dependency's full license text is in its own repository and in the module or package cache of a machine that has built Psmith.
