import { createRequire } from "node:module";
import { relative, resolve } from "node:path";

import { DEP_GRAPH_DB_PATH } from "../indexer/dep-graph.js";
import { canonicalizePathCase } from "../paths.js";
import {
  findWorkspaceProject,
  isPathWithin,
  loadWorkspaceForProject
} from "../workspace/workspace.js";

const require = createRequire(import.meta.url);

export type DepGraphResult = {
  symbol: string;
  definedIn: string | null;
  importedBy: string[];
  imports: string[];
  calledBy: SymbolCallResult[];
  calls: SymbolCallResult[];
  routes: HttpRouteResult[];
};

export type SymbolCallResult = {
  symbol: string;
  filePath: string;
  lineStart: number;
};

export type HttpRouteResult = {
  method: string;
  path: string;
  filePath: string;
  lineStart: number;
  framework: string;
};

export type DepGraphFormat = "detailed" | "compact";
export type DepGraphScope = "symbol" | "project";

export type ProjectGraphFileSummary = {
  filePath: string;
  symbolCount: number;
  importedByCount: number;
  importsCount: number;
  sampleSymbols: string[];
};

export type ProjectGraphEdge = {
  from: string;
  to: string;
};

export type ProjectGraphSummary = {
  totalFiles: number;
  totalSymbols: number;
  totalImportEdges: number;
  totalRoutes: number;
  topFiles: ProjectGraphFileSummary[];
  edges: ProjectGraphEdge[];
  routes: HttpRouteResult[];
};

type DepGraphToolOptions = {
  sqlitePath?: string;
  codebasePath?: string | null;
  format?: DepGraphFormat;
  scope?: DepGraphScope;
  maxItems?: number;
  includeWorkspace?: boolean;
};

type SymbolLocationRow = {
  file_path: string;
};

type FilePathRow = {
  file_path: string;
};

type SymbolCallRow = {
  symbol: string;
  file_path: string;
  line_start: number;
};

type HttpRouteRow = {
  method: string;
  route_path: string;
  file_path: string;
  line_start: number;
  framework: string;
};

export class DepGraphTool {
  private db: import("node:sqlite").DatabaseSync | null = null;
  private readonly sqlitePath: string;
  private readonly codebasePath: string | null;
  private readonly projectPaths: string[];

  constructor(options: DepGraphToolOptions = {}) {
    this.sqlitePath = options.sqlitePath ?? DEP_GRAPH_DB_PATH;
    this.codebasePath = options.codebasePath ? canonicalizePathCase(options.codebasePath) : null;
    const workspace = this.codebasePath
      ? loadWorkspaceForProject(this.codebasePath)
      : null;
    this.projectPaths = workspace?.projects.map((project) => project.path) ??
      (this.codebasePath ? [this.codebasePath] : []);
  }

  query(symbolName: string): DepGraphResult {
    const symbol = normalizeSymbolName(symbolName);
    const definedIn = this.findSymbolFile(symbol);

    if (!definedIn) {
      return {
        symbol,
        definedIn: null,
        importedBy: [],
        imports: [],
        calledBy: [],
        calls: [],
        routes: []
      };
    }

    return {
      symbol,
      definedIn,
      importedBy: this.findImportedBy(definedIn),
      imports: this.findImports(definedIn),
      calledBy: this.findCalledBy(symbol),
      calls: this.findCalls(symbol),
      routes: this.findRoutes(symbol)
    };
  }

  /**
   * Build a bounded, project-scoped dependency overview directly from SQLite
   * so agents can orient across a repository in a single compact call (~2-5 KB).
   */
  queryProjectGraph(maxItems: number = 25, includeWorkspace: boolean = false): ProjectGraphSummary {
    const cap = Math.max(1, Math.min(100, Math.trunc(maxItems)));
    const db = this.getDb();
    const isInScope = (filePath: string): boolean => {
      if (!includeWorkspace && this.codebasePath) {
        return isPathWithin(filePath, this.codebasePath);
      }
      return this.isKnownProjectPath(filePath);
    };

    const symbolRows = db
      .prepare("SELECT symbol_name, file_path FROM symbol_locations ORDER BY file_path, line_start")
      .all() as Array<{ symbol_name?: unknown; file_path?: unknown }>;

    const symbolsByFile = new Map<string, string[]>();
    let totalSymbols = 0;
    for (const row of symbolRows) {
      if (typeof row.symbol_name !== "string" || typeof row.file_path !== "string") {
        continue;
      }
      if (!isInScope(row.file_path)) {
        continue;
      }
      totalSymbols += 1;
      const list = symbolsByFile.get(row.file_path) ?? [];
      list.push(row.symbol_name);
      symbolsByFile.set(row.file_path, list);
    }

    const importRows = db
      .prepare("SELECT source_file, imported_file FROM file_imports ORDER BY source_file, imported_file")
      .all() as Array<{ source_file?: unknown; imported_file?: unknown }>;

    const importsCountByFile = new Map<string, number>();
    const importedByCountByFile = new Map<string, number>();
    const validEdges: ProjectGraphEdge[] = [];
    const allFiles = new Set<string>(symbolsByFile.keys());

    for (const row of importRows) {
      if (typeof row.source_file !== "string" || typeof row.imported_file !== "string") {
        continue;
      }
      if (!isInScope(row.source_file) || !isInScope(row.imported_file)) {
        continue;
      }
      allFiles.add(row.source_file);
      allFiles.add(row.imported_file);
      importsCountByFile.set(row.source_file, (importsCountByFile.get(row.source_file) ?? 0) + 1);
      importedByCountByFile.set(
        row.imported_file,
        (importedByCountByFile.get(row.imported_file) ?? 0) + 1
      );
      validEdges.push({ from: row.source_file, to: row.imported_file });
    }

    const routeRows = db
      .prepare(
        `SELECT method, route_path, file_path, line_start, framework
         FROM http_routes ORDER BY file_path, line_start`
      )
      .all()
      .map(parseHttpRouteRow)
      .filter((row): row is HttpRouteRow => row !== null)
      .filter((row) => isInScope(row.file_path));

    const fileSummaries: ProjectGraphFileSummary[] = [...allFiles]
      .map((filePath) => {
        const symbols = symbolsByFile.get(filePath) ?? [];
        return {
          filePath,
          symbolCount: symbols.length,
          importedByCount: importedByCountByFile.get(filePath) ?? 0,
          importsCount: importsCountByFile.get(filePath) ?? 0,
          sampleSymbols: symbols.slice(0, 4)
        };
      })
      .sort((a, b) => {
        const scoreDiff =
          (b.importedByCount * 3 + b.importsCount + b.symbolCount) -
          (a.importedByCount * 3 + a.importsCount + a.symbolCount);
        return scoreDiff !== 0 ? scoreDiff : a.filePath.localeCompare(b.filePath);
      });

    const topFileSet = new Set(fileSummaries.slice(0, cap).map((entry) => entry.filePath));
    const prioritizedEdges = [...validEdges].sort((a, b) => {
      const aScore = (topFileSet.has(a.from) ? 1 : 0) + (topFileSet.has(a.to) ? 1 : 0);
      const bScore = (topFileSet.has(b.from) ? 1 : 0) + (topFileSet.has(b.to) ? 1 : 0);
      return bScore - aScore;
    });

    return {
      totalFiles: allFiles.size,
      totalSymbols,
      totalImportEdges: validEdges.length,
      totalRoutes: routeRows.length,
      topFiles: fileSummaries.slice(0, cap),
      edges: prioritizedEdges.slice(0, cap),
      routes: routeRows.slice(0, cap).map((row) => ({
        method: row.method,
        path: row.route_path,
        filePath: row.file_path,
        lineStart: row.line_start,
        framework: row.framework
      }))
    };
  }

  close(): void {
    this.db?.close();
    this.db = null;
  }

  private findSymbolFile(symbolName: string): string | null {
    const rows = this.getDb()
      .prepare(
        "SELECT file_path FROM symbol_locations WHERE symbol_name = ? ORDER BY line_start"
      )
      .all(symbolName)
      .map(parseSymbolLocationRow)
      .filter((row): row is SymbolLocationRow => row !== null);
    if (this.projectPaths.length === 0) {
      return rows[0]?.file_path ?? null;
    }

    const currentProjectMatch = this.codebasePath
      ? rows.find((row) => isPathWithin(row.file_path, this.codebasePath!))
      : null;
    return currentProjectMatch?.file_path ??
      rows.find((row) =>
        this.projectPaths.some((projectPath) => isPathWithin(row.file_path, projectPath))
      )?.file_path ??
      null;
  }

  private findImportedBy(filePath: string): string[] {
    return this.getDb()
      .prepare("SELECT source_file AS file_path FROM file_imports WHERE imported_file = ? ORDER BY source_file")
      .all(filePath)
      .map(parseFilePathRow)
      .filter((row): row is FilePathRow => row !== null)
      .filter((row) => this.isKnownProjectPath(row.file_path))
      .map((row) => row.file_path);
  }

  private findImports(filePath: string): string[] {
    return this.getDb()
      .prepare("SELECT imported_file AS file_path FROM file_imports WHERE source_file = ? ORDER BY imported_file")
      .all(filePath)
      .map(parseFilePathRow)
      .filter((row): row is FilePathRow => row !== null)
      .filter((row) => this.isKnownProjectPath(row.file_path))
      .map((row) => row.file_path);
  }

  private findCalledBy(symbolName: string): SymbolCallResult[] {
    return this.getDb()
      .prepare(
        `SELECT caller_symbol AS symbol, caller_file AS file_path, line_start
         FROM symbol_calls WHERE callee_symbol = ?
         ORDER BY caller_file, line_start`
      )
      .all(symbolName)
      .map(parseSymbolCallRow)
      .filter((row): row is SymbolCallRow => row !== null)
      .filter((row) => this.isKnownProjectPath(row.file_path))
      .map(toSymbolCallResult);
  }

  private findCalls(symbolName: string): SymbolCallResult[] {
    return this.getDb()
      .prepare(
        `SELECT callee_symbol AS symbol, caller_file AS file_path, line_start
         FROM symbol_calls WHERE caller_symbol = ?
         ORDER BY line_start, callee_symbol`
      )
      .all(symbolName)
      .map(parseSymbolCallRow)
      .filter((row): row is SymbolCallRow => row !== null)
      .filter((row) => this.isKnownProjectPath(row.file_path))
      .map(toSymbolCallResult);
  }

  private findRoutes(symbolName: string): HttpRouteResult[] {
    return this.getDb()
      .prepare(
        `SELECT method, route_path, file_path, line_start, framework
         FROM http_routes WHERE handler_symbol = ?
         ORDER BY file_path, line_start`
      )
      .all(symbolName)
      .map(parseHttpRouteRow)
      .filter((row): row is HttpRouteRow => row !== null)
      .filter((row) => this.isKnownProjectPath(row.file_path))
      .map((row) => ({
        method: row.method,
        path: row.route_path,
        filePath: row.file_path,
        lineStart: row.line_start,
        framework: row.framework
      }));
  }

  private isKnownProjectPath(filePath: string): boolean {
    return this.projectPaths.length === 0 ||
      this.projectPaths.some((projectPath) => isPathWithin(filePath, projectPath));
  }

  private getDb(): import("node:sqlite").DatabaseSync {
    if (!this.db) {
      const { DatabaseSync } = require("node:sqlite") as typeof import("node:sqlite");
      this.db = new DatabaseSync(this.sqlitePath);
      this.db.exec(`
        PRAGMA journal_mode = WAL;
        PRAGMA busy_timeout = 30000;

        CREATE TABLE IF NOT EXISTS file_imports (
          source_file TEXT NOT NULL,
          imported_file TEXT NOT NULL,
          PRIMARY KEY (source_file, imported_file)
        );

        CREATE TABLE IF NOT EXISTS symbol_locations (
          symbol_name TEXT NOT NULL,
          file_path TEXT NOT NULL,
          line_start INTEGER,
          PRIMARY KEY (symbol_name, file_path)
        );

        CREATE TABLE IF NOT EXISTS symbol_calls (
          caller_symbol TEXT NOT NULL,
          caller_file TEXT NOT NULL,
          callee_symbol TEXT NOT NULL,
          line_start INTEGER NOT NULL,
          PRIMARY KEY (caller_symbol, caller_file, callee_symbol, line_start)
        );

        CREATE TABLE IF NOT EXISTS http_routes (
          method TEXT NOT NULL,
          route_path TEXT NOT NULL,
          handler_symbol TEXT NOT NULL,
          file_path TEXT NOT NULL,
          line_start INTEGER NOT NULL,
          framework TEXT NOT NULL,
          PRIMARY KEY (method, route_path, file_path, line_start)
        );
      `);
    }

    return this.db;
  }
}

export function formatDepGraphResult(
  result: DepGraphResult,
  codebasePath?: string | null
): string {
  const definedIn = result.definedIn
    ? displayPath(result.definedIn, codebasePath)
    : "Not found";
  const importedBy = formatPathList(result.importedBy, codebasePath);
  const imports = formatPathList(result.imports, codebasePath);
  const calledBy = formatCallList(result.calledBy, codebasePath);
  const calls = formatCallList(result.calls, codebasePath);
  const routes = formatRouteList(result.routes, codebasePath);

  return [
    `Symbol: ${result.symbol}()`,
    `Defined in: ${definedIn}`,
    "",
    `Imported by (${result.importedBy.length} files):`,
    importedBy,
    "",
    "This file imports:",
    imports,
    "",
    `Called by (${result.calledBy.length} symbols):`,
    calledBy,
    "",
    `Calls (${result.calls.length} symbols):`,
    calls,
    "",
    `HTTP routes (${result.routes.length}):`,
    routes
  ].join("\n");
}

export function formatDepGraphCompact(
  result: DepGraphResult,
  codebasePath?: string | null,
  maxItems: number = 20
): string {
  const cap = Math.max(1, Math.min(100, Math.trunc(maxItems)));
  const definedIn = result.definedIn
    ? displayPath(result.definedIn, codebasePath)
    : "Not found";
  const formatCapped = (items: string[]): string => {
    if (items.length === 0) return "none";
    const shown = items.slice(0, cap);
    const remaining = items.length - shown.length;
    return remaining > 0 ? `${shown.join(", ")} (+${remaining} more)` : shown.join(", ");
  };

  return [
    `symbol: ${result.symbol}`,
    `defined_in: ${definedIn}`,
    `imported_by (${result.importedBy.length}): ${formatCapped(
      result.importedBy.map((filePath) => displayPath(filePath, codebasePath))
    )}`,
    `imports (${result.imports.length}): ${formatCapped(
      result.imports.map((filePath) => displayPath(filePath, codebasePath))
    )}`,
    `called_by (${result.calledBy.length}): ${formatCapped(
      result.calledBy.map((call) => `${call.symbol}@${displayPath(call.filePath, codebasePath)}:${call.lineStart}`)
    )}`,
    `calls (${result.calls.length}): ${formatCapped(
      result.calls.map((call) => `${call.symbol}:${call.lineStart}`)
    )}`,
    `routes (${result.routes.length}): ${formatCapped(
      result.routes.map((route) => `${route.method} ${route.path} (${route.framework})`)
    )}`
  ].join("\n");
}

export function formatProjectGraphCompact(
  summary: ProjectGraphSummary,
  codebasePath?: string | null
): string {
  const lines: string[] = [
    `project_graph: files=${summary.totalFiles} symbols=${summary.totalSymbols} edges=${summary.totalImportEdges} routes=${summary.totalRoutes}`
  ];

  if (summary.topFiles.length > 0) {
    lines.push("", `nodes (${summary.topFiles.length}/${summary.totalFiles}):`);
    for (const file of summary.topFiles) {
      const shownPath = displayPath(file.filePath, codebasePath);
      const syms = file.sampleSymbols.length > 0 ? ` [${file.sampleSymbols.join(", ")}]` : "";
      lines.push(
        `  - ${shownPath} (in:${file.importedByCount} out:${file.importsCount} syms:${file.symbolCount})${syms}`
      );
    }
  }

  if (summary.edges.length > 0) {
    lines.push("", `edges (${summary.edges.length}/${summary.totalImportEdges}):`);
    for (const edge of summary.edges) {
      lines.push(`  - ${displayPath(edge.from, codebasePath)} -> ${displayPath(edge.to, codebasePath)}`);
    }
  }

  if (summary.routes.length > 0) {
    lines.push("", `routes (${summary.routes.length}/${summary.totalRoutes}):`);
    for (const route of summary.routes) {
      lines.push(
        `  - ${route.method} ${route.path} -> ${displayPath(route.filePath, codebasePath)}:${route.lineStart} (${route.framework})`
      );
    }
  }

  if (summary.totalFiles === 0) {
    lines.push("", "No indexed graph data found. Run: infimium index");
  }

  return lines.join("\n");
}

export function runDepGraph(
  symbolName: string,
  options: DepGraphToolOptions = {}
): string {
  const tool = new DepGraphTool(options);
  const scope = options.scope ?? (symbolName.trim() === "" || symbolName.trim() === "*" ? "project" : "symbol");
  const maxItems = options.maxItems ?? 25;

  try {
    if (scope === "project") {
      return formatProjectGraphCompact(
        tool.queryProjectGraph(maxItems, options.includeWorkspace ?? false),
        options.codebasePath
      );
    }

    const result = tool.query(symbolName);
    if (options.format === "compact") {
      return formatDepGraphCompact(result, options.codebasePath, maxItems);
    }

    return formatDepGraphResult(result, options.codebasePath);
  } finally {
    tool.close();
  }
}

function formatPathList(paths: string[], codebasePath?: string | null): string {
  if (paths.length === 0) {
    return "  None";
  }

  return paths.map((filePath) => `  → ${displayPath(filePath, codebasePath)}`).join("\n");
}

function formatCallList(calls: SymbolCallResult[], codebasePath?: string | null): string {
  if (calls.length === 0) return "  None";
  return calls
    .map((call) => `  → ${call.symbol}() — ${displayPath(call.filePath, codebasePath)}:${call.lineStart}`)
    .join("\n");
}

function formatRouteList(routes: HttpRouteResult[], codebasePath?: string | null): string {
  if (routes.length === 0) return "  None";
  return routes
    .map(
      (route) =>
        `  → ${route.method} ${route.path} — ${displayPath(route.filePath, codebasePath)}:${route.lineStart} (${route.framework})`
    )
    .join("\n");
}

function displayPath(filePath: string, codebasePath?: string | null): string {
  if (!codebasePath) {
    return filePath;
  }

  const relativePath = relative(codebasePath, filePath);
  if (relativePath && !relativePath.startsWith("..")) {
    return relativePath;
  }

  const workspace = loadWorkspaceForProject(codebasePath);
  const project = workspace ? findWorkspaceProject(workspace, filePath) : null;
  if (project) {
    return `${project.id}:${relative(project.path, filePath)}`;
  }
  return "[outside workspace]";
}

function normalizeSymbolName(symbolName: string): string {
  return symbolName.trim().replace(/\(\)$/, "");
}

function parseSymbolLocationRow(row: unknown): SymbolLocationRow | null {
  if (!isRecord(row) || typeof row.file_path !== "string") {
    return null;
  }

  return { file_path: row.file_path };
}

function parseFilePathRow(row: unknown): FilePathRow | null {
  if (!isRecord(row) || typeof row.file_path !== "string") {
    return null;
  }

  return { file_path: row.file_path };
}

function parseSymbolCallRow(row: unknown): SymbolCallRow | null {
  if (
    !isRecord(row) ||
    typeof row.symbol !== "string" ||
    typeof row.file_path !== "string" ||
    typeof row.line_start !== "number"
  ) return null;
  return { symbol: row.symbol, file_path: row.file_path, line_start: row.line_start };
}

function toSymbolCallResult(row: SymbolCallRow): SymbolCallResult {
  return { symbol: row.symbol, filePath: row.file_path, lineStart: row.line_start };
}

function parseHttpRouteRow(row: unknown): HttpRouteRow | null {
  if (
    !isRecord(row) ||
    typeof row.method !== "string" ||
    typeof row.route_path !== "string" ||
    typeof row.file_path !== "string" ||
    typeof row.line_start !== "number" ||
    typeof row.framework !== "string"
  ) return null;
  return {
    method: row.method,
    route_path: row.route_path,
    file_path: row.file_path,
    line_start: row.line_start,
    framework: row.framework
  };
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}
