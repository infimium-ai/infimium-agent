# Infimium RDT (Requirements, Design & Tasks Engine)

Native Go planning, verification, and roadmap engine for Infimium with an embedded React/Vite dashboard.

## Architecture

- **`cmd/infimium-rdt/`**: Standalone CLI, loopback HTTP server, and stdio MCP server binary.
- **`internal/planning/`**: Evidence-based RDT planning engine, snapshot capture/freshness verification, work-graph DAG compiler, and stage caching.
- **`internal/indexer/`**: Native source decoder, PostgreSQL AST analyzer (`pg_query_go/v6`), Dart/TS/JS symbol parser, and Flutter contract extractor.
- **`internal/ollama/`**: Pure-Go ByteLevel BPE tokenizer (Qwen3 / Qwen3.5), SQLite inference lease, and local generation adapter.
- **`internal/store/` & `internal/memory/`**: SQLite roadmap store (`maps.db`), calendar scheduler, background runtime watcher, unified diffing, and project memory bridge (`infimium.db`).
- **`internal/contracts/` & `internal/graph/`**: OpenAPI 3.0 / JSON Schema contract diffing and project-scoped graph engineering.
- **`internal/server/`, `internal/mcp/`, `internal/observability/`**: Loopback-only HTTP server with Bearer auth & CSP, stdio JSON-RPC 2.0 MCP server (`graph_engineering`, `infimium_getmap`, `infimium_map`), and observability endpoints.
- **`ui/` & `ui_embed.go`**: React/Vite dashboard embedded into the Go binary via `//go:embed`.

## Build & Test

```sh
# Run Go test suite
cd rdt && go test ./...

# Build UI bundle and standalone Go binary
npm install --prefix rdt
npm run build --prefix rdt
```

## Usage

```sh
# Check local environment readiness
./rdt/bin/infimium-rdt doctor --project /absolute/project --local-dev --host-only

# Start local loopback dashboard
./rdt/bin/infimium-rdt serve --project /absolute/project --local-dev --host-only --open

# Start stdio MCP server
./rdt/bin/infimium-rdt mcp --project /absolute/project --local-dev
```
