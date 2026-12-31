[![CI](https://github.com/luuuc/sense/actions/workflows/ci.yml/badge.svg)](https://github.com/luuuc/sense/actions/workflows/ci.yml)  [![CodeQL](https://github.com/luuuc/sense/actions/workflows/codeql.yml/badge.svg)](https://github.com/luuuc/sense/actions/workflows/codeql.yml) [![Lint](https://github.com/luuuc/sense/actions/workflows/lint.yml/badge.svg)](https://github.com/luuuc/sense/actions/workflows/lint.yml) [![Maintainability](https://qlty.sh/gh/luuuc/projects/sense/maintainability.svg)](https://qlty.sh/gh/luuuc/projects/sense) [![Code Coverage](https://qlty.sh/gh/luuuc/projects/sense/coverage.svg)](https://qlty.sh/gh/luuuc/projects/sense) [![codecov](https://codecov.io/gh/luuuc/sense/branch/main/graph/badge.svg?token=NLSNKLB31O)](https://codecov.io/gh/luuuc/sense) [![OpenSSF Best Practices](https://www.bestpractices.dev/projects/12729/badge)](https://www.bestpractices.dev/projects/12729)

# Sense ⠎⠑⠝⠎⠑

**An MCP server for codebase context, built for AI coding agents.**

![Side-by-side comparison: Without Sense (19 tool calls, 356K tokens, 121s) vs With Sense (5 tool calls, 109K tokens, 48s)](docs/comparison.svg)

Your AI agent reads 19 files to answer "who calls this function?" because it has the text of your codebase but never the map. It re-derives structure on every task, burns tokens chasing grep chains, and hallucinates dependencies that don't exist. Sense indexes your repo once and serves a symbol graph plus semantic code search over MCP. Claude Code, Cursor, Codex CLI, and any MCP client finish the same task in 10 tool calls instead of 19, on 156K tokens instead of 228K, with the same correctness ([bench/](bench/)).

One binary, one local index, four tools for your AI. No SaaS account, no API key, no cloud dependency.

> Sense sits on your machine, has no learning curve, and isn't for you. It's for your AI.

New here? Start with [the Guide](GUIDE.md) for a map to every doc, by who you are.

## What Sense believes

A codebase is structure, not just text. The graph of what calls what, what breaks what, and how the team writes is real, knowable, and worth holding onto. Sense keeps it on your machine and hands it to your AI.

The rest follows from that. Local, because your code is yours. Read-only, because understanding shouldn't require permission to change things. Four tools, because your AI needs a few that work, not a hundred to pick from.

These aren't features. They're the reason Sense looks the way it does.

## What Your AI Gets

Four tools for your AI. A full CLI for you. No sprawl.

| Tool | Capability |
|---|---|
| `sense_graph` | Symbol relationships, callers, callees, inheritance, tests, dead code |
| `sense_search` | Hybrid bi-encoder + cross-encoder semantic code search with keyword and text fallback |
| `sense_blast` | Blast radius, affected code, affected tests, risk score |
| `sense_conventions` | Detected project conventions from source |

Your AI stops reading 30 files to answer "who calls this?" It stops hallucinating dependencies. It stops writing code that's correct but doesn't match how your team writes code.

### Convention detection

Of the four tools, convention detection is the one nobody else does well. AI tools don't just struggle with structure. They struggle with style. They write correct code that doesn't follow how YOUR codebase writes code.

Sense detects patterns from your actual source code: key types and their declarations, framework idioms (Rails associations, Go interfaces, Django models, SwiftUI views), architectural layers, and naming conventions. Your AI follows these patterns because it sees them, not because it was told about them. Convention detection isn't a feature. It's the thing that makes AI-written code feel like it belongs.

## What changes

Measured across 7 real-world codebases ([Discourse](https://github.com/discourse/discourse), [Flask](https://github.com/pallets/flask), [Next.js](https://github.com/vercel/next.js/), [Axum](https://github.com/tokio-rs/axum), [Gin](https://github.com/gin-gonic/gin), [Javalin](https://github.com/javalin/javalin), and a private e-commerce repo).
Full methodology and raw data: [`bench/`](bench/). Head-to-head leaderboard against Serena, Probe, GitNexus, code-search MCPs: [`docs/bench-leaderboard.svg`](docs/bench-leaderboard.svg).

| Metric | Claude Code (Opus 4.6) | Claude Code (Opus 4.6) + Sense | Change |
|---|---|---|---|
| Tool calls per task | 19 | 10 | -47% |
| Tokens per task | 228K | 156K | -32% |
| Cost per task | $0.42 | $0.31 | -26% |
| Session time | 91s | 73s | -19% |
| Score per 100K tokens | 0.19 | 0.30 | +64% |
| Score per minute | 0.28 | 0.38 | +37% |

Same correctness, dramatically less work. Sense doesn't make the model smarter. It gives the model structural understanding so it stops wasting effort.

### Structural tasks

Tasks that require understanding code relationships, not just reading text, are where Sense pulls ahead.

| Task type | Baseline | + Sense | Why |
|---|---|---|---|
| Blast radius | 0.17 | 0.25 | Pre-computed dependency graph vs. manual grep chains |
| Find callers | 0.27 | 0.33 | Graph lookup vs. reading dozens of files |
| Dead code | 0.00 | 0.05 | Baseline can't do this at all |
| Semantic search | 0.36 | 0.38 | Two-stage retrieval (bi-encoder + cross-encoder) with text fallback |

### Where Sense doesn't help

Sense is structural understanding, not a general search engine. For tasks that are fundamentally text-grep (find a log message, locate a string literal), plain grep is the right tool and Sense adds nothing. Search text fallback (ripgrep) bridges some of this gap, but it's a fallback, not a replacement.

## Install

```bash
curl -fsSL https://luuuc.github.io/sense/install.sh | sh
```

Or download the binary for your OS from the [latest release](https://github.com/luuuc/sense/releases/latest), unzip, and move `sense` somewhere on your `PATH`.

### Verify a release (optional)

Every release's checksums file is signed with [Sigstore](https://www.sigstore.dev/) (keyless, bound to this repository's release workflow). With [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) installed:

```bash
cosign verify-blob \
  --certificate-identity-regexp '^https://github.com/luuuc/sense/\.github/workflows/release\.yml@refs/tags/v.+$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate sense_<version>_checksums.txt.pem \
  --signature sense_<version>_checksums.txt.sig \
  sense_<version>_checksums.txt
```

Artifacts also carry [build provenance attestations](https://docs.github.com/en/actions/concepts/security/artifact-attestations): `gh attestation verify sense_<version>_<os>_<arch>.tar.gz --owner luuuc`.

### With Go (1.26+)

```bash
go install github.com/luuuc/sense/cmd/sense@latest
```

## Index Your Codebase

```bash
cd /path/to/project && sense scan
```

Parses your code with tree-sitter, extracts symbols and relationships, embeds everything with a bundled ONNX model, and writes a local `.sense/` index. Incremental on every run.

## Connect Your AI

```bash
cd /path/to/project && sense setup
```

Auto-detects installed AI tools (Claude Code, Cursor, Codex CLI, OpenCode, Windsurf, and Cline) and writes each one's integration configs:

- **`.mcp.json`** / **`.cursor/mcp.json`** / **`.codex/config.toml`** / **`opencode.json`**, the MCP server entry for the detected tool (or any MCP client)
- **`CLAUDE.md`** / **`.cursorrules`** / **`AGENTS.md`**, routing guidance with a tool substitution table, written from a single shared source
- **`.claude/settings.json`**, lifecycle hooks that nudge Claude toward Sense tools
- **`.claude/skills/`** and **`.opencode/skills/`**, workflow skills for exploration, impact analysis, and conventions

Windsurf and Cline read MCP servers only from their global settings, so for those two `sense setup` writes `AGENTS.md` and prints the one entry to add by hand.

No manual setup. Run `sense setup` and your AI has structural understanding.

Sense also generates `.sense/summary.md`, a cold-start map of your codebase (top namespaces, hub symbols, entry points, conventions). Your AI reads it at session start and immediately knows the shape of the project. Zero tool calls to orient. In Claude Code, session start rebuilds it when the code has changed. Other tools see the version from the last `sense scan`.

To re-configure after upgrading Sense:

```bash
sense setup
```

## Setup & forget

After `sense setup`, there's nothing left to do. Before each answer, the MCP server your editor already launches checks which files changed and re-indexes them, so the answer matches your files whether the edit came from your AI, your own editor, a `git pull`, or a branch switch. No second process to start, no `--watch` to remember. The summary regenerates on every scan. Your AI gets faster answers and burns fewer tokens, and you just stop noticing the friction that used to be there.

## How It Works

Sense parses your codebase with tree-sitter, extracts symbols (functions, classes, modules, methods) and their relationships (calls, imports, inheritance), embeds each symbol with a bundled quantized ONNX model, and stores everything in a local SQLite index at `.sense/`.

```bash
cd /path/to/project && sense scan
```

From that moment on, your AI can ask structural questions via MCP. These are what your AI calls. You can run them manually for verification. See [CLI.md](CLI.md) for the full reference.

Before it answers, the MCP server compares the dates and sizes of your files and folders with those it saved after the last update, and re-indexes what changed. With nothing changed this takes 15 ms on a repo of 15,000 files. Nothing runs between questions, except the embeddings the last update left to write, and no file is held open. Terminal commands do the same check. After a very large change, such as a branch switch across hundreds of commits, an answer waits up to 10 seconds. If the update needs longer, Sense answers from the index it has, and says so in the answer. Any number of editor windows, worktrees and terminals can run at once: they take turns to update.

### Performance

Sense disappears into your workflow. Queries resolve in milliseconds, so your AI reasons about structure without ever stalling.

| Operation | Measured (p50 / p95) |
|---|---|
| Graph query | 0.2ms / 3ms |
| Blast radius | 0.1ms / 10ms |
| Conventions | 16ms / 16ms |
| Cold start | 48ms |
| Full scan | 4.9s |
| Incremental scan | 2.3s |

Measured on Sense's own codebase (382 files, 4,032 symbols). Run `sense benchmark` on your project for local numbers.

## What Sense Is Not

Not a code editor. Not a token optimizer. Not a search engine. Not a feature-count competitor. Not dependent on anything. The non-goals are not omissions, they are the shape of the product. Full account: [NON-GOALS.md](NON-GOALS.md).

## Supported Platforms

| Platform | Status |
|---|---|
| Linux amd64 | Supported |
| Linux arm64 | Supported |
| macOS Apple Silicon (arm64) | Supported |
| macOS Intel (amd64) | Supported (legacy) |
| Windows | Supported using WSL2 |

Windows native builds are not yet available. Use WSL2 with the Linux binary.

macOS Intel still ships a binary and works, but it requires macOS 10.15 (Catalina) or later and is pinned to an older bundled runtime (ONNX Runtime 1.23.1) because Microsoft dropped macOS x86_64 runtime builds after that version. That dependency is frozen and cannot advance, so Apple Silicon is the recommended Mac target.

## Requirements

- ~60 MB disk for the binary
- 100-200 MB for the `.sense/` index (varies with project size)

## Language Support

Sense uses tree-sitter for parsing. It ships with extractors for 18 languages across two tiers:

**Full tier.** Symbols, calls, inheritance, imports, blast radius, semantic search, and framework-specific inference:

| Language | Framework support |
|---|---|
| **Ruby** | Rails (associations, callbacks, routes), Stimulus, Turbo |
| **TypeScript / JavaScript** | React (JSX component calls), NestJS (guards, interceptors, `useClass`/`@Inject` provider swaps), Next.js (wrapped route handlers, server actions, `fetch` and SWR calls to their route), Angular (`inject()`, templates and the components they show, routes, abstract services); typed receivers, constructor injection, tsconfig paths, workspaces and barrels |
| **Go** | Gin (route handlers and middleware); calls through struct fields, functions passed as values, typed receivers, imports through `go.mod` |
| **Rust** | Axum (route handlers, `State`/`Extension`); typed receivers, trait objects, `use` paths through the crate module tree and Cargo workspaces |
| **C#** | ASP.NET Core: MediatR (`Send`/`Publish` to handlers), DI registrations; namespaces and `using` directives, typed receivers |
| **PHP** | Laravel (Eloquent relations, container bindings), Symfony (Messenger handlers and event listeners reached from the code that dispatches to them) |
| **Kotlin** | Spring-style DI read structurally (no Spring-specific model): constructor-injected holders, interface beans reach their callers, Spring Data repositories reach their entity; packages and imports, extension functions, typed receivers |
| **Java** | Spring-style DI read structurally (no Spring-specific model): injected fields and constructor parameters, interface beans reach their callers, Spring Data repositories reach their entity; packages and imports, typed receivers, call chains |
| **Svelte** | SvelteKit (route files, `$lib`): component tags, event handlers, stores and template expressions linked to the TypeScript they use |
| **Vue** | Vue 3 single-file components: component tags (also ones the app registers by name), event handlers, bound attributes and `{{ }}` linked to the TypeScript they use |
| **ERB** | Stimulus, Turbo (cross-language edges to JS controllers) |

**Standard tier.** Symbols, calls, inheritance, imports, blast radius, and semantic search:

| Language | Notes |
|---|---|
| **Python** | Django (models, URL patterns), FastAPI (routes, Depends) |
| **Swift** | SwiftUI (views, property wrappers, environment values), extensions, Swift package modules, typed receivers |
| **Dart** | Flutter (widgets joined to their state and to the code Flutter runs for them): calls followed through fields, generics, mixins, extensions and `await`, across packages and `part` files |
| **Elixir** | Phoenix (templates joined to their view, controller renders, `<.component>` tags): calls read through `alias` and `import`, modules picked in config, protocols and behaviours to their implementations |
| **C++** | Classes, structs, namespaces (`::` scoping) |
| **C** | Functions, structs, enums |
| **Scala** | Classes, traits, objects |

C++, C, and Scala use a table-driven generic extractor, each ~25 lines of config rather than a handwritten walker. Python, Rust, PHP, Swift, Dart and Elixir have dedicated extractors, and C#, Kotlin and Java add a dedicated walker on top of their table-driven config. See [CONTRIBUTING-A-LANGUAGE.md](CONTRIBUTING-A-LANGUAGE.md) to add a new language, and [CONTRIBUTING-A-FRAMEWORK.md](CONTRIBUTING-A-FRAMEWORK.md) to add framework support (plus the dead-code fine-graining that goes with it).

## Articles

Deep-dives on codebase intelligence, the benchmark methodology, and the thinking behind Sense: [ARTICLES.md](ARTICLES.md).

## Feedback

File issues at [github.com/luuuc/sense/issues](https://github.com/luuuc/sense/issues).

## Development

```bash
make build    # build the binary
make test     # run tests
make lint     # run linters
make ci       # all of the above
```

## Contributing

Sense is feature-complete for v1. Outside contributions are accepted in three areas: new languages and frameworks, dead-code fine-graining for a language or framework, and AI-tool integrations. Bug fixes are always welcome; net-new features are not. The full scope and step-by-step guides are in [CONTRIBUTING.md](CONTRIBUTING.md):

- [CONTRIBUTING-A-LANGUAGE.md](CONTRIBUTING-A-LANGUAGE.md), a new language.
- [CONTRIBUTING-A-FRAMEWORK.md](CONTRIBUTING-A-FRAMEWORK.md), framework support and dead-code fine-graining.
- [CONTRIBUTING-AN-AI-TOOL.md](CONTRIBUTING-AN-AI-TOOL.md), a new AI coding tool integration.

## License

MIT. See [LICENSE](LICENSE).
