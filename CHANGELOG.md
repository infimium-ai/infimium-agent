# Changelog

## 0.5.14

- Added deterministic PostgreSQL/Supabase SQL symbol extraction (`CREATE TABLE`, `VIEW`, `MATERIALIZED VIEW`, `FUNCTION`/`PROCEDURE` with `SECURITY DEFINER`, `TRIGGER`, RLS `CREATE POLICY`, `ENABLE ROW LEVEL SECURITY`, `INDEX`, and `pg_cron` `cron.schedule` jobs).
- Added mobile and backend config file indexing (`pubspec.yaml`, `AndroidManifest.xml`, `Info.plist`, `*.entitlements`, `build.gradle`, `build.gradle.kts`, `settings.gradle*`, `Podfile`, `supabase/config.toml`) and metadata extraction for SPA/Flutter empty-body `index.html` files.
- Fixed Dart 3.8 null-aware collection/map element parsing (`'key': ?value`, `[?item]`), added Dart `enum`, `mixin`, `extension`, and `extension type` extraction, enabled error-tolerant Tree-sitter traversal, and added Supabase Edge Function (`Deno.serve` / `serve`) symbol and route extraction.
- Upgraded `dep_graph` with `format: "compact"`, `max_items`, and strictly project-scoped `scope: "project"` (`infimium dep-graph --project`) for compact whole-repo orientation (~2–6 KB) without leaking sibling workspace projects.
- Upgraded `infimium watch` and MCP auto-index with unified code/SQL/config globs, recursive `fs.watch` acceleration, and startup stale-index catch-up.
- Added configurable token-budgeted context packing (`max_context_tokens` / `--max-tokens`) to `plan`.
- Added macOS/Windows case-canonical path normalization (`canonicalizePathCase`) and case-insensitive index cleanup to eliminate duplicate `Desktop`/`desktop` rows in SQLite.

## 0.5.13

- Added the `infimium_issue` MCP tool and `infimium issue` CLI command so users can raise bug reports, feature requests, enhancements, questions, documentation updates, or feedback directly through their AI agent.
- Added safe non-sensitive version/OS diagnostics, local staging under `data/issues`, pre-filled GitHub issue URL fallback, and automatic GitHub REST API submission when a token or authenticated `gh` CLI is available.
- Updated `README.md` with documentation and examples for `infimium_issue` and `infimium issue`.

## 0.5.12

- Reconciled C# dynamic grammar loading and language definitions with upstream `main`.
- Bumped MCP server package metadata in `server.json` to 0.5.12.

## 0.5.11

- Added immediate initial evaluation on `infimium update start` so background memory syncing runs at launch without waiting for the initial interval timer.
- Added intelligent workspace change comprehension that detects modified, added, and deleted files to produce structured progress summaries.
- Synchronized automatic updates with the active memory scratchpad and `project_state.updated_at`, keeping `infimium resume` and `get_context` accurately updated.
- Added real-time timestamped terminal logging for foreground auto-update watchers.
- Modernized and expanded `README.md` with architecture diagrams, complete CLI command tables, MCP tool documentation, and troubleshooting guides.

## 0.5.10

- Added `infimium update` and the `infimium_update` MCP tool for manual memory checkpoints and opt-in automatic updates.
- Persisted project-scoped update settings and episodic graphs linking tasks, files, and handoff notes.
- Made `get_context` read saved context by default without a repository rescan. Use `--refresh` or `infimium update` to refresh filesystem context.
- Removed implicit reindexing from MCP retrieval calls; use indexing commands or the existing auto-index watcher to update the index.
- Added memory-first handoff guidance and tests for project isolation, scheduling, deduplication, and CLI/MCP access.

## 0.5.3

### Bug Fixes
- Fixed Node/npm version detection on Windows when `npm --version` outputs config warnings before the version.
- Added WASM fallback for TypeScript and JavaScript parsing when native tree-sitter bindings fail.
- Fixed index status check on Windows where path separator and case differences caused false "0 files indexed" reports.
- Fixed `--no-workspace` flag to skip workspace indexing even when an existing manifest is found.
- Added Windows Ollama binary detection in common install locations.

### UX Enhancements
- `infimium doctor` now shows a rich index breakdown: code files, symbols, doc files, and doc chunks instead of a simple count.
- Doctor warns when code files are indexed but 0 symbols were extracted, indicating a parser failure.
- Added `--verbose` / `-v` flag to `infimium index` for per-file logging (processed, skipped, or failed with reason).
- Index command now pre-checks Ollama reachability before starting code indexing and shows a clear fix message if Ollama is down.
- Index summary now shows count of files that failed to produce symbols, with a hint to use `--verbose`.

## 0.5.2

- Preserved the executable permission on the published CLI entrypoint so MCP clients can launch Infimium directly.

## 0.5.1

- Stopped setup from accidentally indexing an entire home directory when run outside a project.
- Added a clear repository-scoped setup command when the selected root is too broad.

## 0.5.0

- Added three-tier project memory: active scratchpad, episodic archive, and semantic ledger.
- Added explicit memory-session completion with local Ollama compaction and deterministic fallback.
- Added memory search, durable ledger updates, supersession history, and seven-day raw-event retention.
- Migrated legacy `project_changes` into session memory without deleting existing data.
- Added tri-zonal context schema v4 with static anchors, dynamic state, and active execution.
- Added task-aware handoffs, bounded memory retrieval, and fresh/stale/missing index health.
- Added a read-only Project Memory view to Infimium Playground.
- Fixed source discovery when a project is opened through a symlink.

## 0.4.4

- Deduplicated concurrent `first_tool_call` telemetry events per install.
- Made anonymous install ID creation atomic across concurrent processes.
- Added runtime source metadata and fixed telemetry package version reporting.

## 0.4.3

- Fixed Playground SPA fallback serving in global npm installs.

## 0.4.2

- Fixed packaged `infimium playground` static asset resolution.
- Added the Infimium app logo to the Playground shell.
- Added a persistent light/dark mode toggle for the Playground.

## 0.4.1

- Added privacy-safe PostHog lifecycle telemetry with opt-out controls.
- Added `infimium telemetry status|on|off`.
- Hardened Playground empty-index behavior on fresh installs.

## 0.4.0

- Added automatic multi-project discovery to `infimium index`, including role inference, dependency suggestions, confirmation, workspace manifest creation, and Playground launch.
- Replaced ChromaDB with an embedded SQLite vector store and removed the Docker service requirement.
- Added global optional configuration so projects no longer need their own `.env` file.
- Added recursive, boundary-aware document splitting and corrupt-document skipping.
- Added on-demand cached Tree-sitter WASM grammars for Go, Rust, and Java.
- Added symbol caller/callee and HTTP-route edges to the dependency graph.

## 0.3.1

- Protected MCP stdio by redirecting serve-mode application logs to stderr.
- Prevented background indexing progress from corrupting JSON-RPC responses.

## 0.3.0

- Added `infimium.workspace.json` for grouping related repositories.
- Added multi-root indexing and a SQLite workspace relationship graph.
- Added cross-project `get_context` summaries without sharing task memory or Git state.
- Added workspace-aware Dart package import resolution across Flutter repositories.
- Added `infimium workspace init`, `show`, `validate`, and `graph` commands.
- Hardened concurrent context reads across agents with bounded SQLite lock waiting.

## 0.2.1

- Fixed `expand_symbol` on fresh installations before the first index.
- Isolated MCP subprocess test data to prevent parallel CI database races.

## 0.2.0

### Context foundation

- Added project-aware build artifact exclusions and `.infimiumignore` support.
- Compressed project-scoped context with YAML output by default.
- Added deterministic project overviews and stale-index pruning.

### Dart and focused retrieval

- Added Dart and Flutter semantic indexing and dependency graph support.
- Added `expand_symbol` for loading a full implementation on demand.
- Changed semantic code search to return compact symbol skeletons first.
