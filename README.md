<p align="center">
  <img src="public/infimium-logo.png" alt="Infimium" width="680" />
</p>

# Infimium

> **The Private Context Layer & Super Brain for AI Coding Agents.**  
> Persistent episodic memory, compact project dependency graphs, and AST-first full-stack indexing (code, SQL, Edge Functions, and mobile configs) — 100% local, zero cloud dependencies, zero token bloat.

---

[![npm version](https://img.shields.io/npm/v/infimium.svg)](https://www.npmjs.com/package/infimium)
[![MCP Badge](https://lobehub.com/badge/mcp/infimium-ai-infimium-agent?style=plastic)](https://lobehub.com/mcp/infimium-ai-infimium-agent)
[![MIT License](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)
[![GitHub Stars](https://img.shields.io/github/stars/infimium-ai/infimium-agent.svg?style=social)](https://github.com/infimium-ai/infimium-agent)

---

## Demo

[![Infimium demo](docs/assets/infimium-demo.gif)](docs/assets/infimium-demo.mp4)

---

## Why Infimium?

Modern AI coding agents face three recurring problems:
1. **Context Window Exhaustion:** Reading massive files or dumping raw repository graphs burns tokens and triggers model amnesia.
2. **Session Amnesia:** When a chat ends, the agent forgets architectural decisions, active tasks, and what changed across files.
3. **Full-Stack Blind Spots:** Standard code indexers miss database migrations (SQL, RLS policies, triggers, `pg_cron`), Edge Functions, and mobile build configs (`pubspec.yaml`, `Info.plist`, `AndroidManifest.xml`, `build.gradle*`).

Infimium solves all three by acting as a **local context, dependency graph, and memory layer**:

```text
Without Infimium:
  50,000+ lines across app + SQL + Edge Functions -> Agent burns ~150k-500k tokens orienting
  grep "payment" -> Misses callers, RLS policies, and Deno.serve webhook routes
  Session resets -> Agent forgets recent architectural decisions and active handoff state

With Infimium:
  dep_graph(scope: "project", format: "compact")
  -> Compact 2-6 KB map of hub files, symbols, import edges & HTTP/Edge routes (~99.5%+ smaller)
  semantic_code_search("ROW LEVEL SECURITY wallet trigger", language: "sql")
  -> Returns compact SQL signatures (tables, RLS policies, SECURITY DEFINER RPCs, pg_cron)
  expand_symbol("calcPropertyValue")
  -> Loads only the exact symbol body needed on demand
  get_context() / infimium resume
  -> Restores active task, scratchpad events, and durable ledger rules instantly
```

---

## Architecture Overview

```mermaid
flowchart TD
    subgraph Agent["AI Agents & IDEs"]
        Cursor["Cursor"]
        Windsurf["Windsurf"]
        Claude["Claude Desktop"]
        CLI["Infimium CLI"]
    end

    subgraph Protocol["Interface Layer"]
        MCP["MCP Server (stdio / json-rpc)"]
        CLIEngine["CLI Command Engine"]
    end

    subgraph Core["Infimium Core Engine"]
        ContextWriter["Context Layer (layer.md)"]
        MemoryEngine["3-Tier Memory Store"]
        GraphEngine["AST, SQL & Dependency Graph"]
        AutoWatch["Real-Time Watcher (fs.watch + Poll)"]
    end

    subgraph LocalStorage["100% Local Storage (~/.infimium)"]
        SQLite[("Embedded SQLite (WAL Mode)")]
        Ollama["Local Ollama (nomic-embed-text)"]
        Parsers["Tree-sitter Native/WASM + SQL Parser"]
    end

    Cursor --> MCP
    Windsurf --> MCP
    Claude --> MCP
    CLI --> CLIEngine

    MCP --> ContextWriter
    MCP --> MemoryEngine
    MCP --> GraphEngine
    MCP --> AutoWatch

    CLIEngine --> MemoryEngine
    CLIEngine --> ContextWriter
    CLIEngine --> AutoWatch

    AutoWatch --> ContextWriter
    AutoWatch --> MemoryEngine
    AutoWatch --> GraphEngine

    MemoryEngine --> SQLite
    GraphEngine --> Parsers
    GraphEngine --> SQLite
    ContextWriter --> SQLite
    Core -.-> Ollama
```

---

## Quick Start (3 Minutes)

### Prerequisites
- **Node.js**: `>= 22.5.0`
- **Ollama** *(Optional, automatically configured)*: For local embeddings (`nomic-embed-text`).

### 1. Initialize in Your Repository

Run setup from the root directory of the project you want to index:

```bash
cd /path/to/your/project
npx infimium@latest setup
```

What `setup` does:
- Creates global configuration at `~/.infimium/.env`.
- Checks/starts Ollama and pulls the fast `nomic-embed-text` embedding model.
- Indexes your repository's code symbols, SQL migrations, Edge Functions, docs, mobile configs, and dependency graph.
- Runs `doctor` verification checks and launches the local **Playground** UI.

> [!NOTE]
> Run setup inside your project directory, not from your home directory (`~`). Infimium prevents broad home directory indexing automatically.

If you don't have Ollama installed yet, let Infimium install it:
```bash
npx infimium@latest setup --install-deps
```

---

## Connect Your AI Agent

Add Infimium to your IDE or MCP client configuration (`mcp_config.json`, Cursor, Windsurf, Claude Desktop, or Goose):

```json
{
  "mcpServers": {
    "infimium": {
      "command": "npx",
      "args": ["-y", "infimium@latest", "serve"]
    }
  }
}
```

To pin a specific repository explicitly, pass `CODEBASE_PATH` and `LOCAL_DOCS_PATH` in `env`:

```json
{
  "mcpServers": {
    "infimium": {
      "command": "npx",
      "args": ["-y", "infimium@latest", "serve"],
      "env": {
        "CODEBASE_PATH": "/absolute/path/to/your/project",
        "LOCAL_DOCS_PATH": "/absolute/path/to/your/project"
      }
    }
  }
}
```

Restart your MCP client. Your agent can now invoke Infimium tools natively:
- *"Use Infimium `dep_graph` with `scope: 'project'` and `format: 'compact'` to orient on this codebase."*
- *"Use Infimium `get_context` to restore our active task and memory before making changes."*
- *"Use Infimium `semantic_code_search` with `language: 'sql'` to find RLS policies and triggers."*
- *"Use Infimium `query_local_docs` to inspect `pubspec.yaml`, `Info.plist`, and `AndroidManifest.xml`."*
- *"Use Infimium `infimium_update` to checkpoint progress."*
- *"Use Infimium `infimium_issue` to raise a bug report, feature request, or feedback item."*

---

## Compact Project Graph & Full-Stack Indexing

Infimium indexes the full stack of modern web, backend, and mobile repositories while keeping MCP responses small enough to fit directly in context:

### Compact Whole-Project Orientation (~2–6 KB)
Get a strictly project-scoped overview of top hub files, symbols, import edges, and HTTP/Edge routes in a single call (without leaking sibling projects from parent workspaces):

```bash
# Compact project-wide dependency & route graph
infimium dep-graph --project

# Compact single-symbol view with capped edge lists
infimium dep-graph "createServer" --compact --max 20
```

### Full-Stack Coverage
- **Application Code (AST-first):** TypeScript, JavaScript, Python, Dart (including **Dart 3.8+ null-aware collection/map elements**, enums, mixins, extensions, and error-tolerant parsing), Go, Rust, Java, C#, Ruby, and PHP.
- **Supabase & Deno Edge Functions:** Automatically extracts `Deno.serve(...)` / `serve(...)` handlers (`edge:<function-name>`) and maps them to `/functions/v1/<function-name>` routes.
- **PostgreSQL & Supabase SQL:** Deterministic SQL parsing for `CREATE TABLE`, `VIEW` / `MATERIALIZED VIEW`, `FUNCTION` / `PROCEDURE` (preserving `SECURITY DEFINER` and `RETURNS`), `TRIGGER`, RLS `CREATE POLICY`, `ENABLE ROW LEVEL SECURITY`, `INDEX`, and `pg_cron` (`cron.schedule`) jobs.
- **Mobile & Backend Configs:** Automatically indexes `pubspec.yaml`, `AndroidManifest.xml`, `Info.plist`, `*.entitlements`, `build.gradle`, `build.gradle.kts`, `settings.gradle*`, `Podfile`, `supabase/config.toml`, and SPA/Flutter `web/index.html` metadata — while automatically excluding generated artifacts (`ios/Pods/**`, `build/**`, `.dart_tool/**`, `android/.gradle/**`).
- **Real-Time Auto-Indexing:** `infimium watch` and the MCP server use recursive `fs.watch` + polling backstop and check for stale/unindexed files on startup so newly added code, SQL migrations, and configs stay indexed automatically.

---

## Autonomous Memory & Real-Time Auto-Update

Infimium gives your agent continuous episodic memory that updates while you work.

### Enable Background Auto-Updates

Run the watcher in your project terminal:

```bash
infimium update start --interval 300
```

- **Immediate Startup Check:** Executes an immediate workspace evaluation right upon starting.
- **Understands Workspace Changes:** Inspects git status and file modification times to generate structured change summaries:
  ```text
  [17:05:12] Memory updated: Auto-detected changes in 3 file(s): M lib/auth.ts, A test/auth_test.ts
  [17:10:12] Workspace clean: No new changes detected.
  ```
- **Live Terminal Logging:** Keeps you informed in real time with timestamped updates.
- **Active Scratchpad Sync:** Updates `project_state.updated_at` and records progress events automatically.

To stop background updates:
```bash
infimium update stop
```

### Manual Memory Checkpoints

Force a memory checkpoint or record specific task notes:

```bash
# Record progress with a note and active task
infimium update refresh --task "Refactor auth" --note "Implemented JWT validation middleware"

# Attach specific files to the checkpoint
infimium update refresh --note "Updated router" --file src/router.ts --file src/auth.ts

# Inspect update configuration and status
infimium update status
```

---

## 3-Tier Project Memory Model

Infimium structures agent memory into three distinct tiers to avoid context blowup:

| Tier | Purpose | Storage & Lifetime |
| :--- | :--- | :--- |
| **Active Scratchpad** | Immediate working memory, active task progress, and live file modifications. | Active session; pruned upon session completion. |
| **Episodic Archive** | Compact summaries of completed tasks, milestones, and blockers. | Long-term SQLite archive. |
| **Semantic Ledger** | Durable project rules, architecture decisions, and conventions across all agents. | Permanent versioned key-value ledger. |

### Recording Decisions & Progress

```bash
# Add a progress note to the active session
infimium remember "Added rate-limit middleware" --type progress --task "Rate limiting"

# Record a durable architecture decision into the semantic ledger
infimium remember "Use Redis-backed counters in production" --type decision

# Check current active memory and recent events
infimium resume
```

### Completing & Compacting a Session

When a task is finished, compact the session scratchpad into a permanent milestone:

```bash
infimium memory complete
```
*(Uses local Ollama compaction if available, with deterministic fallback).*

---

## Raising Issues, Features & Feedback (`infimium_issue`)

Whenever you encounter a bug, want a new feature, or have feedback while working in your IDE, ask your AI agent to raise it directly via the `infimium_issue` MCP tool — or use the CLI:

- **Via AI Agent (MCP):**
  - *"Raise an Infimium feature request using `infimium_issue`: support Swift AST indexing."*
  - *"Use `infimium_issue` to report a bug: `infimium doctor` misses custom Ollama port."*

- **Via CLI:**
  ```bash
  # Raise a bug, feature request, enhancement, question, docs, or feedback item
  infimium issue --category feature --title "Add Swift grammar support" --description "Support Swift symbol extraction."

  # Quick positional description or dry-run preview
  infimium issue --dry-run "dep_graph misses dynamic imports in ESM files"

  # List locally staged or submitted issues
  infimium issue list --limit 10
  ```

- **How it works:**
  - Attaches only non-sensitive runtime diagnostics (`Infimium` version, `Node.js` version, OS/arch — no code, paths, or secrets). Disable anytime with `include_diagnostics: false` or `--no-diagnostics`.
  - Submits directly to GitHub (`infimium-ai/infimium-agent` by default, or `INFIMIUM_ISSUE_REPO`) when `INFIMIUM_GITHUB_TOKEN`, `GITHUB_TOKEN`, `GH_TOKEN`, or authenticated `gh` CLI (`gh auth login`) is present.
  - Always saves a local JSON record under `~/.infimium/data/issues/` and returns a bounded, pre-filled `newIssueUrl` fallback if offline or unauthenticated.

---

## Token Economics: ~99.5%+ Initial Token Reduction

Infimium uses an **AST-first & compact-graph retrieval strategy**. Instead of feeding full files into the agent context, `dep_graph --project` returns a compact map (~2–6 KB) and `semantic_code_search` returns lightweight symbol signatures:

```text
Full implementation payload:  ~1,460 tokens
AST signature skeleton:            ~8 tokens
Initial payload reduction:       ~99.5%
```

Agents browse compact graphs and signatures first, then fetch full implementations on demand via `expand_symbol`.

Explore token savings in your repository with the local UI:
```bash
infimium playground
```
Navigate to **Token Economics** to see measured token differentials across your codebase.

---

## CLI Command Reference

| Command | Usage | Description |
| :--- | :--- | :--- |
| `setup` | `infimium setup [--install-deps]` | Interactive setup (Ollama, models, SQLite, indexer, playground). |
| `doctor` | `infimium doctor` | Runs health checks on Node/npm, Ollama, models, parsers, and SQLite. |
| `status` | `infimium status` | Displays indexed files, symbol counts, and memory state. |
| `index` | `infimium index [--yes] [--no-workspace] [--no-playground] [--verbose]` | Scans and indexes code, SQL, docs, mobile configs, and dependencies. |
| `watch` | `infimium watch [--interval <sec>] [--debounce <sec>] [--once]` | Continuous file indexer daemon using `fs.watch` + polling. |
| `update` | `infimium update [refresh\|start\|stop\|status]` | Records memory checkpoints or runs periodic auto-updates. |
| `issue` | `infimium issue [--title <t>] [--category <c>] [--dry-run] "<description>"` | Raises a bug report, feature request, or feedback item (or `issue list`). |
| `remember` | `infimium remember "<note>" [--type <t>] [--task <t>]` | Adds a progress note, decision, or milestone to memory. |
| `resume` | `infimium resume` | Displays active task, last update time, and scratchpad events. |
| `memory` | `infimium memory [resume\|remember\|start\|complete\|search\|ledger]` | Manages sessions, compacts milestones, and queries the durable ledger. |
| `get-context` | `infimium get-context [--refresh] [--format yaml\|json]` | Outputs the tri-zonal context layer (`layer.md`). |
| `code-search` | `infimium code-search "<query>" [--lang <lang>] [--top-k <n>]` | Semantically searches code & SQL and returns compact symbol signatures. |
| `expand-symbol` | `infimium expand-symbol "<symbol>"` | Retrieves the full implementation for an indexed symbol. |
| `dep-graph` | `infimium dep-graph "<symbol>" [--compact] [--max <n>]` / `--project` | Displays callers, callees, imports, HTTP/Edge routes, or a compact project graph. |
| `docs-search` | `infimium docs-search "<query>" [--top-k <n>]` | Semantically searches local docs & mobile/Supabase configs. |
| `plan` | `infimium plan "<task>" [--dry-run] [--write] [--max-tokens <n>]` | Generates a token-budgeted implementation plan grounded in repo context. |
| `playground` | `infimium playground` | Launches the local interactive web dashboard. |
| `workspace` | `infimium workspace` | Manages federated multi-project workspaces. |
| `telemetry` | `infimium telemetry [on\|off]` | Enables or disables anonymous privacy-safe lifecycle telemetry. |
| `serve` | `infimium serve` *(default)* | Starts the Infimium MCP server over stdio. |

---

## MCP Tools Reference

When Infimium runs as an MCP server (`infimium serve`), it exposes **13 tools** to AI agents:

| MCP Tool | Primary Use Case | Key Arguments |
| :--- | :--- | :--- |
| `hello_infimium` | Confirms MCP server connectivity and health. | None |
| `get_context` | Reads stored YAML/JSON repo overview, active memory, and handoff graph without rescanning. | `refresh` (boolean), `limit` (number), `format` (`yaml`\|`json`), `project_path` (string) |
| `infimium_update` | Refreshes episodic memory, logs notes, or configures automatic updates. | `action` (`refresh`\|`start`\|`stop`\|`status`), `note`, `task`, `handoff`, `files`, `interval_seconds`, `project_path` |
| `infimium_issue` | Raises any user-defined issue, bug, feature request, enhancement, question, docs item, or feedback. | `action` (`create`\|`list`), `title`, `description`, `category`, `severity`, `steps_to_reproduce`, `expected_behavior`, `actual_behavior`, `labels`, `repository`, `include_diagnostics`, `dry_run`, `limit` |
| `semantic_code_search` | Finds code & SQL symbols by natural language intent and returns compact signatures. | `query` (string), `language` (string), `top_k` (number), `project_path` (string) |
| `expand_symbol` | Fetches the full source implementation of one symbol returned by `semantic_code_search`. | `symbol_name` (string), `file_path` (string), `project_path` (string) |
| `dep_graph` | Inspects callers, callees, imports, HTTP/Edge routes, or a compact project graph (~2–6 KB). | `symbol_name` (string), `scope` (`symbol`\|`project`), `format` (`detailed`\|`compact`), `max_items` (number), `project_path` (string) |
| `query_local_docs` | Searches Markdown, text, HTML, PDF docs, and mobile/Supabase configs. | `query` (string), `top_k` (number), `project_path` (string) |
| `project_memory` | Manages active scratchpads, completes/compacts sessions, searches history, or updates the ledger. | `action` (`resume`\|`remember`\|`complete`\|`search`\|`ledger`\|`supersede`), `note`, `task`, `event_type`, `query`, `key`, `value`, `category`, `limit`, `use_model`, `project_path` |
| `plan` | Generates a token-budgeted implementation plan grounded in repository context. | `task` (string), `dry_run` (boolean), `write_plan` (boolean), `output_path` (string), `top_k` (number), `language` (string), `max_context_tokens` (number), `project_path` (string) |
| `web_search` | Performs external web searches *(optional, requires API key)*. | `query` (string), `max_results` (number) |
| `fetch_url` | Fetches a URL and extracts clean Markdown or plain text. | `url` (string), `extract` (`markdown`\|`text`) |
| `shell` | Executes sandboxed, allowlisted terminal commands with timeouts. | `command` (string), `cwd` (string), `timeout` (number) |

---

## Environment Variables

Configure these in `~/.infimium/.env`, a project `.env`, or your MCP client `env` block:

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| `CODEBASE_PATH` | Current working directory | Target repository root for code indexing, search, and dependency graphs. |
| `LOCAL_DOCS_PATH` | `./docs` (or `CODEBASE_PATH`) | Directory scanned for docs and mobile/Supabase config files. |
| `OLLAMA_HOST` | `http://localhost:11434` | Local Ollama HTTP endpoint for embeddings (`nomic-embed-text`). |
| `INFIMIUM_MEMORY_MODEL` | `llama3.1` | Optional local Ollama model for session memory compaction. |
| `INFIMIUM_PLAN_MODEL` | `llama3.1` | Optional local Ollama model for `plan` generation. |
| `INFIMIUM_DATA_DIR` | `~/.infimium/data` | Override directory for SQLite databases and local issue records. |
| `INFIMIUM_AUTO_INDEX` | `true` | Set to `false` to disable background auto-indexing inside `infimium serve`. |
| `INFIMIUM_TELEMETRY` | `true` | Set to `false` to disable anonymous lifecycle telemetry. |
| `INFIMIUM_GITHUB_TOKEN` | *(optional)* | GitHub token for direct submission via `infimium_issue` (also reads `GITHUB_TOKEN`, `GH_TOKEN`, or `gh auth token`). |
| `INFIMIUM_ISSUE_REPO` | `infimium-ai/infimium-agent` | Default `owner/repo` target for `infimium_issue`. |
| `SHELL_ALLOWLIST` | `ls,git,npm,npx` | Comma-separated commands allowed by the `shell` MCP tool. |
| `SEARCH_API_KEY` / `SEARCH_PROVIDER` | `tinyfish` | Optional credentials for the `web_search` MCP tool (`tinyfish`, `brave`, or `serp`). |

---

## Multi-Project Workspaces

If your repository contains multiple packages (e.g., monorepo with Flutter app, backend API, and shared libraries):

```bash
infimium index
```

Infimium automatically discovers sub-projects by scanning for `package.json`, `pubspec.yaml`, `Cargo.toml`, and `go.mod`. It creates `infimium.workspace.json` and federates cross-project symbol dependencies while isolating project memory and `dep_graph --project` views strictly per project.

For single-repo or non-interactive CI indexing:
```bash
# Index only the current project without parent workspace discovery
infimium index --no-workspace --no-playground --verbose

# Accept detected workspace non-interactively
infimium index --yes --no-playground
```

---

## Local Architecture & Supported Languages

- **Embedded SQLite (WAL Mode):** Fast local storage for vectors, dependency graphs, checkpoints, and 3-tier memory. Zero Docker or external database servers required.
- **Case-Canonical Path Normalization:** Normalizes macOS/Windows on-disk path casing (`Desktop` vs. `desktop`) while preserving symlinks, preventing duplicate index rows.
- **Supported Languages:**
  - **Bundled:** TypeScript, JavaScript, Python, Dart (including Dart 3.8+ null-aware elements), PostgreSQL/Supabase SQL.
  - **Dynamic WASM:** Go, Rust, Java, Ruby, PHP, C#.
  - **Docs & Mobile/Backend Configs:** Markdown, Text, PDF, HTML (including SPA/Flutter shells), `pubspec.yaml`, `AndroidManifest.xml`, `Info.plist`, `build.gradle*`, `settings.gradle*`, `Podfile`, `*.entitlements`, `supabase/config.toml`.
- **Boundary-Aware Chunking:** Documentation indexing respects Markdown headings, code blocks, and paragraph boundaries.
- **Ignore Rules:** Honors `.gitignore`, `.infimiumignore`, and built-in rules (excluding `node_modules`, `ios/Pods`, `.dart_tool`, `build`, binaries, and caches).

---

## Privacy Guarantee

Infimium is designed for maximum privacy:
- **100% Local:** Source code, SQL migrations, documentation, embeddings, dependency graphs, memory notes, and queries never leave your local machine.
- **Optional Anonymous Telemetry:** Anonymous lifecycle telemetry (`setup_completed`, `doctor_run`) helps improve installation reliability. It contains **no code, no paths, no prompts, and no identifiers**.

Disable anytime:
```bash
infimium telemetry off
```
or in your environment:
```env
INFIMIUM_TELEMETRY=false
```

---

## Troubleshooting

### Database is locked (`Failed to start Infimium: Database is locked`)
Another Infimium process (e.g., `infimium watch` or `infimium playground`) is currently holding a write lock on SQLite. Stop the conflicting process with `Ctrl+C` before running manual index migrations.

### Re-indexing After Upgrading
If you upgraded from an older version and want to pick up newly supported SQL migrations, mobile configs, or Dart 3.8 symbols immediately, run:
```bash
infimium index --no-workspace --no-playground --verbose
```

### Health Check Diagnostic
If any tool or index behavior seems unexpected, run:
```bash
infimium doctor
```
Every failed check outputs an exact copy-paste command to fix the issue.

---

## License & Contributing

Infimium is open source under the [MIT License](LICENSE). Contributions, bug reports, and pull requests are warmly welcomed via [GitHub](https://github.com/infimium-ai/infimium-agent) — or straight from your AI agent using `infimium_issue`.
