import { createHash } from "node:crypto";
import { realpathSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { basename, dirname, isAbsolute, relative, resolve, sep } from "node:path";

import { glob } from "glob";

import type { Config } from "../config.js";
import { dataPath } from "../paths.js";
import { createVectorClient, type VectorMetadata } from "../vector-store.js";
import { CodeParser, type CodeSymbol } from "./code-parser.js";
import { DepGraphBuilder, DEP_GRAPH_DB_PATH } from "./dep-graph.js";
import {
  createProjectFilePolicy,
  filterProjectFiles
} from "./project-files.js";

const COLLECTION_NAME = "infimium_code";
const OLLAMA_EMBEDDING_MODEL = "nomic-embed-text";
const CODE_INDEX_SCHEMA_VERSION = "2";
const OLLAMA_TIMEOUT_MS = 30_000;
const SQLITE_DB_PATH = dataPath("infimium_code.db");
const require = createRequire(import.meta.url);

export type CodeIndexStats = {
  filesProcessed: number;
  symbolsIndexed: number;
  filesSkipped: number;
  filesPruned: number;
  filesFailed: number;
};

type CodeMetadata = VectorMetadata & {
  name: string;
  type: CodeSymbol["type"];
  filePath: string;
  lineStart: number;
  lineEnd: number;
  language: CodeSymbol["language"];
  signature: string;
  projectPath: string;
};

type IndexedCodeFileRow = {
  file_path: string;
  content_hash: string;
  indexed_at: number;
  symbol_count: number;
};

type CollectionLike = {
  delete(args: { where: { filePath: string } }): Promise<unknown>;
  get(args: { include: Array<"metadatas"> }): Promise<{
    metadatas?: Array<Record<string, unknown> | null>;
  }>;
  upsert(args: {
    ids: string[];
    embeddings: number[][];
    documents: string[];
    metadatas: CodeMetadata[];
  }): Promise<unknown>;
};

type VectorClientLike = {
  getOrCreateCollection(args: {
    name: string;
    embeddingFunction: null;
  }): Promise<CollectionLike>;
};

export class CodeIndexer {
  private readonly vectors: VectorClientLike;
  private readonly ollamaHost: string;
  private readonly parser: CodeParser;
  private readonly sqlitePath: string;
  private db: import("node:sqlite").DatabaseSync | null = null;

  constructor(
    config: Pick<Config, "ollamaHost">,
    vectorClient: VectorClientLike = createVectorClient(),
    parser: CodeParser = new CodeParser(),
    sqlitePath: string = SQLITE_DB_PATH,
    private readonly depGraphSqlitePath: string = DEP_GRAPH_DB_PATH
  ) {
    this.vectors = vectorClient;
    this.ollamaHost = config.ollamaHost;
    this.parser = parser;
    this.sqlitePath = resolve(sqlitePath);
  }

  async indexCodebase(dirPath: string, options: { verbose?: boolean } = {}): Promise<CodeIndexStats> {
    const rootPath = resolve(dirPath);
    const verbose = options.verbose ?? false;
    const collection = await this.getCollection();
    const filePaths = await this.findCodeFiles(rootPath);
    const stats: CodeIndexStats = {
      filesProcessed: 0,
      symbolsIndexed: 0,
      filesSkipped: 0,
      filesPruned: 0,
      filesFailed: 0
    };

    this.initializeDb();
    stats.filesPruned = await this.pruneStaleFiles(collection, rootPath, filePaths);
    const vectorFilePaths = await this.readVectorFilePaths(collection);

    if (verbose) {
      console.log(`[verbose] Found ${filePaths.length} code files to index in ${rootPath}`);
    }

    for (const filePath of filePaths) {
      let result: { skipped: boolean; symbolsIndexed: number; attempted: boolean };
      try {
        result = await this.indexFile(collection, filePath, rootPath, vectorFilePaths);
      } catch (error: unknown) {
        stats.filesFailed += 1;
        if (verbose) {
          const message = error instanceof Error ? error.message : String(error);
          console.log(`  [FAIL]   ${relative(rootPath, filePath)} — ${message}`);
        }
        continue;
      }

      if (result.skipped) {
        stats.filesSkipped += 1;
        if (verbose) {
          console.log(`  [skip]   ${relative(rootPath, filePath)} (unchanged)`);
        }
        continue;
      }

      if (result.symbolsIndexed === 0 && result.attempted) {
        stats.filesFailed += 1;
        if (verbose) {
          console.log(`  [FAIL]   ${relative(rootPath, filePath)} — 0 symbols (parser may have failed)`);
        }
      } else {
        if (verbose) {
          console.log(`  [index]  ${relative(rootPath, filePath)} — ${result.symbolsIndexed} symbol(s)`);
        }
      }

      stats.filesProcessed += 1;
      stats.symbolsIndexed += result.symbolsIndexed;
    }

    const depGraphBuilder = new DepGraphBuilder(this.vectors, this.depGraphSqlitePath);
    try {
      await depGraphBuilder.buildGraph(rootPath);
    } finally {
      depGraphBuilder.close();
    }

    if (verbose) {
      console.log(`\n[verbose] Index summary:`);
      console.log(`  Processed: ${stats.filesProcessed} files, ${stats.symbolsIndexed} symbols`);
      console.log(`  Skipped:   ${stats.filesSkipped} files (unchanged)`);
      console.log(`  Failed:    ${stats.filesFailed} files (0 symbols extracted)`);
      console.log(`  Pruned:    ${stats.filesPruned} stale files`);
    }

    return stats;
  }

  close(): void {
    this.db?.close();
    this.db = null;
  }

  private async getCollection(): Promise<CollectionLike> {
    return this.vectors.getOrCreateCollection({
      name: COLLECTION_NAME,
      embeddingFunction: null
    });
  }

  private async findCodeFiles(rootPath: string): Promise<string[]> {
    const policy = await createProjectFilePolicy(rootPath);
    const matches = await glob("**/*.{ts,tsx,mts,cts,js,jsx,mjs,cjs,gs,py,dart,go,rs,java,cs,rb,php}", {
      cwd: policy.rootPath,
      absolute: true,
      nodir: true,
      follow: true,
      ignore: [
        ...policy.globIgnorePatterns,
        "**/*.test.ts",
        "**/*.spec.ts"
      ]
    });

    return filterProjectFiles(matches, policy);
  }

  private async pruneStaleFiles(
    collection: CollectionLike,
    rootPath: string,
    currentFilePaths: string[]
  ): Promise<number> {
    const currentFiles = new Set(currentFilePaths);
    const rows = this.getDb()
      .prepare("SELECT file_path FROM indexed_code_files")
      .all() as Array<{ file_path?: unknown }>;
    const staleFiles = rows
      .map((row) => row.file_path)
      .filter((filePath): filePath is string => typeof filePath === "string")
      .filter((filePath) => isWithinRoot(filePath, rootPath))
      .filter((filePath) => !currentFiles.has(filePath));

    for (const filePath of staleFiles) {
      await collection.delete({ where: { filePath } });
      this.getDb()
        .prepare("DELETE FROM indexed_code_files WHERE file_path = ?")
        .run(filePath);
    }

    return staleFiles.length;
  }

  private async indexFile(
    collection: CollectionLike,
    filePath: string,
    projectPath: string,
    vectorFilePaths: Set<string>
  ): Promise<{ skipped: boolean; symbolsIndexed: number; attempted: boolean }> {
    const content = await readFile(filePath, "utf8");
    const contentHash = hashContent(content);

    if (this.isUnchanged(filePath, contentHash, vectorFilePaths)) {
      return { skipped: true, symbolsIndexed: 0, attempted: false };
    }

    const symbols = await this.parser.parseFileAsync(filePath);
    await collection.delete({ where: { filePath } });

    if (symbols.length > 0) {
      await this.storeSymbols(collection, symbols, projectPath);
    }

    this.upsertIndexedCodeFile(filePath, contentHash, symbols.length);

    return { skipped: false, symbolsIndexed: symbols.length, attempted: true };
  }

  private async readVectorFilePaths(collection: CollectionLike): Promise<Set<string>> {
    const result = await collection.get({ include: ["metadatas"] });
    return new Set(
      (result.metadatas ?? [])
        .map((metadata) => metadata?.filePath)
        .filter((filePath): filePath is string => typeof filePath === "string")
        .map(canonicalFilePath)
    );
  }

  private async storeSymbols(
    collection: CollectionLike,
    symbols: CodeSymbol[],
    projectPath: string
  ): Promise<void> {
    const ids: string[] = [];
    const embeddings: number[][] = [];
    const documents: string[] = [];
    const metadatas: CodeMetadata[] = [];

    for (const symbol of symbols) {
      ids.push(`${symbol.filePath}::${symbol.name}::${symbol.lineStart}`);
      embeddings.push(await this.embedSymbol(symbol.bodyText));
      documents.push(symbol.bodyText);
      metadatas.push({
        name: symbol.name,
        type: symbol.type,
        filePath: symbol.filePath,
        lineStart: symbol.lineStart,
        lineEnd: symbol.lineEnd,
        language: symbol.language,
        signature: symbol.signatureText,
        projectPath
      });
    }

    await collection.upsert({
      ids,
      embeddings,
      documents,
      metadatas
    });
  }

  private async embedSymbol(bodyText: string): Promise<number[]> {
    const promptText = bodyText.length > 4000 ? bodyText.slice(0, 4000) : bodyText;
    const response = await fetch(`${this.ollamaHost}/api/embeddings`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({
        model: OLLAMA_EMBEDDING_MODEL,
        prompt: promptText
      }),
      signal: AbortSignal.timeout(OLLAMA_TIMEOUT_MS)
    });

    if (!response.ok) {
      throw new Error(`Ollama embedding failed with HTTP ${response.status}`);
    }

    const body = (await response.json()) as { embedding?: unknown };
    if (!Array.isArray(body.embedding) || !body.embedding.every((value) => typeof value === "number")) {
      throw new Error("Ollama embedding response did not contain a numeric embedding");
    }

    return body.embedding;
  }

  private isUnchanged(
    filePath: string,
    contentHash: string,
    vectorFilePaths: Set<string>
  ): boolean {
    const row = this.getDb()
      .prepare(
        "SELECT file_path, content_hash, indexed_at, symbol_count FROM indexed_code_files WHERE file_path = ?"
      )
      .get(filePath);
    const indexedFile = parseIndexedCodeFileRow(row);

    return indexedFile?.content_hash === contentHash && (
      indexedFile.symbol_count === 0 || vectorFilePaths.has(canonicalFilePath(filePath))
    );
  }

  private upsertIndexedCodeFile(
    filePath: string,
    contentHash: string,
    symbolCount: number
  ): void {
    this.getDb()
      .prepare(
        `INSERT OR REPLACE INTO indexed_code_files
          (file_path, content_hash, indexed_at, symbol_count)
         VALUES (?, ?, ?, ?)`
      )
      .run(filePath, contentHash, Date.now(), symbolCount);
  }

  private getDb(): import("node:sqlite").DatabaseSync {
    if (!this.db) {
      const { DatabaseSync } = require("node:sqlite") as typeof import("node:sqlite");
      this.db = new DatabaseSync(this.sqlitePath);
      this.db.exec(`
        PRAGMA journal_mode = WAL;
        PRAGMA busy_timeout = 30000;

        CREATE TABLE IF NOT EXISTS indexed_code_files (
          file_path TEXT PRIMARY KEY,
          content_hash TEXT,
          indexed_at INTEGER,
          symbol_count INTEGER
        )
      `);
    }

    return this.db;
  }

  private initializeDb(): void {
    this.getDb();
  }
}

function hashContent(content: string): string {
  return createHash("sha256")
    .update(`${CODE_INDEX_SCHEMA_VERSION}\0${content}`)
    .digest("hex");
}

function parseIndexedCodeFileRow(row: unknown): IndexedCodeFileRow | null {
  if (!isRecord(row)) {
    return null;
  }

  const filePath = row.file_path;
  const contentHash = row.content_hash;
  const indexedAt = row.indexed_at;
  const symbolCount = row.symbol_count;
  if (
    typeof filePath !== "string" ||
    typeof contentHash !== "string" ||
    typeof indexedAt !== "number" ||
    typeof symbolCount !== "number"
  ) {
    return null;
  }

  return {
    file_path: filePath,
    content_hash: contentHash,
    indexed_at: indexedAt,
    symbol_count: symbolCount
  };
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

function isWithinRoot(filePath: string, rootPath: string): boolean {
  const relativePath = relative(canonicalFilePath(rootPath), canonicalFilePath(filePath));
  return (
    relativePath === "" ||
    (relativePath !== ".." &&
      !relativePath.startsWith(`..${sep}`) &&
      !isAbsolute(relativePath))
  );
}

function canonicalFilePath(filePath: string): string {
  const resolvedPath = resolve(filePath);
  try {
    return realpathSync.native(resolvedPath);
  } catch {
    try {
      return resolve(realpathSync.native(dirname(resolvedPath)), basename(resolvedPath));
    } catch {
      return resolvedPath;
    }
  }
}
