import { resolve } from "node:path";

import { createVectorClient } from "../vector-store.js";
import {
  CircuitBreaker,
  CircuitBreakerOpenError,
  isTransientError,
  type RetryConfig,
  retryWithBackoff
} from "./resilience.js";

const COLLECTION_NAME = "infimium_docs";
export const DEFAULT_OLLAMA_HOST = "http://localhost:11434";
const OLLAMA_EMBEDDING_MODEL = "nomic-embed-text";
const MAX_TOP_K = 50;
const OLLAMA_TIMEOUT_MS = 30_000;

export type DocResult = {
  content: string;
  filePath: string;
  score: number;
  chunkIndex: number;
};

type DocsMetadata = {
  filePath?: unknown;
  chunkIndex?: unknown;
  projectPath?: unknown;
};

type QueryResultLike = {
  documents?: Array<Array<string | null>>;
  metadatas?: Array<Array<DocsMetadata | null>>;
  distances?: Array<Array<number | null>>;
};

type CollectionLike = {
  count(): Promise<number>;
  query(args: {
    queryEmbeddings: number[][];
    nResults: number;
    include: Array<"documents" | "metadatas" | "distances">;
    where?: { projectPath: { $eq: string } };
  }): Promise<QueryResultLike>;
};

type VectorClientLike = {
  getOrCreateCollection(args: {
    name: string;
    embeddingFunction: null;
  }): Promise<CollectionLike>;
};

type LocalDocsSearchOptions = {
  localDocsPath: string | null;
  ollamaHost?: string;
  vectorClient?: VectorClientLike;
  retryConfig?: RetryConfig;
};

export class LocalDocsUnavailableError extends Error {
  readonly details: string | undefined;

  constructor(details?: string) {
    const message = details
      ? `Local docs unavailable: ${details}`
      : "Local docs unavailable. Embedded vector index could not be opened.";
    super(message);
    this.name = "LocalDocsUnavailableError";
    this.details = details;
  }
}

export class LocalDocsNotConfiguredError extends Error {
  constructor() {
    super("Add LOCAL_DOCS_PATH to your .env");
    this.name = "LocalDocsNotConfiguredError";
  }
}

export class LocalDocsEmptyError extends Error {
  constructor() {
    super("No docs indexed. Run: infimium index");
    this.name = "LocalDocsEmptyError";
  }
}

export class LocalDocsDegradedError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "LocalDocsDegradedError";
  }
}

export class LocalDocsSearch {
  private readonly localDocsPath: string | null;
  private readonly ollamaHost: string;
  private readonly vectorClient: VectorClientLike;
  private readonly ollamaCircuitBreaker: CircuitBreaker;
  private readonly retryConfig: RetryConfig | undefined;

  constructor(options: LocalDocsSearchOptions) {
    this.localDocsPath = options.localDocsPath ? resolve(options.localDocsPath) : null;
    this.ollamaHost = options.ollamaHost ?? DEFAULT_OLLAMA_HOST;
    this.vectorClient = options.vectorClient ?? createVectorClient();
    this.retryConfig = options.retryConfig;
    this.ollamaCircuitBreaker = new CircuitBreaker(3, 10_000, 1);
  }

  async search(query: string, topK: number): Promise<DocResult[]> {
    const localDocsPath = this.localDocsPath;
    if (!localDocsPath) {
      throw new LocalDocsNotConfiguredError();
    }
    if (!Number.isFinite(topK) || topK < 1) {
      topK = 5;
    }
    topK = Math.min(MAX_TOP_K, Math.max(1, Math.trunc(topK)));

    try {
      const collection = await this.getCollection();
      const results = await this.queryCollection(collection, query, topK, localDocsPath);
      return deduplicateAdjacentChunks(results).slice(0, topK);
    } catch (error: unknown) {
      if (error instanceof CircuitBreakerOpenError) {
        throw new LocalDocsDegradedError(
          "Local docs search is temporarily unavailable (Ollama unreachable). Try again in a few seconds."
        );
      }

      if (isTransientError(error)) {
        throw new LocalDocsDegradedError(
          "Local docs search is temporarily unavailable (Ollama unreachable). Try again in a few seconds."
        );
      }

      if (
        error instanceof LocalDocsUnavailableError ||
        error instanceof LocalDocsNotConfiguredError ||
        error instanceof LocalDocsEmptyError ||
        error instanceof LocalDocsDegradedError
      ) {
        throw error;
      }

      throw error;
    }
  }

  private async getCollection(): Promise<CollectionLike> {
    try {
      return await this.vectorClient.getOrCreateCollection({
        name: COLLECTION_NAME,
        embeddingFunction: null
      });
    } catch (error: unknown) {
      if (isTransientError(error)) {
        throw new LocalDocsUnavailableError();
      }

      throw new LocalDocsUnavailableError(
        error instanceof Error ? error.message : "Unknown error opening vector store"
      );
    }
  }

  private async queryCollection(
    collection: CollectionLike,
    query: string,
    topK: number,
    projectPath: string
  ): Promise<DocResult[]> {
    try {
      const count = await collection.count();
      if (count === 0) {
        throw new LocalDocsEmptyError();
      }

      const queryEmbedding = await this.embedQueryWithRetry(query);
      const rawResults = await collection.query({
        queryEmbeddings: [queryEmbedding],
        nResults: topK * 2,
        include: ["documents", "metadatas", "distances"],
        where: { projectPath: { $eq: projectPath } }
      });

      return parseQueryResults(rawResults);
    } catch (error: unknown) {
      if (error instanceof LocalDocsEmptyError) {
        throw error;
      }

      if (isTransientError(error)) {
        throw new LocalDocsUnavailableError();
      }

      throw new LocalDocsUnavailableError(
        error instanceof Error ? error.message : "Vector store query error"
      );
    }
  }

  private async embedQueryWithRetry(query: string): Promise<number[]> {
    return retryWithBackoff(
      () => this.ollamaCircuitBreaker.execute(() => this.embedQuery(query)),
      (error) => isTransientError(error) && !(error instanceof CircuitBreakerOpenError),
      this.retryConfig
    );
  }

  private async embedQuery(query: string): Promise<number[]> {
    const response = await fetch(`${this.ollamaHost}/api/embeddings`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({
        model: OLLAMA_EMBEDDING_MODEL,
        prompt: query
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
}

function parseQueryResults(result: QueryResultLike): DocResult[] {
  const documents = result.documents?.[0] ?? [];
  const metadatas = result.metadatas?.[0] ?? [];
  const distances = result.distances?.[0] ?? [];
  const parsed: DocResult[] = [];

  for (const [index, content] of documents.entries()) {
    const metadata = metadatas[index];
    if (typeof content !== "string" || !metadata) {
      continue;
    }

    const filePath = metadata.filePath;
    const chunkIndex = metadata.chunkIndex;
    if (typeof filePath !== "string" || typeof chunkIndex !== "number") {
      continue;
    }

    const distance = distances[index] ?? 1;
    parsed.push({
      content,
      filePath,
      chunkIndex,
      score: distanceToScore(distance)
    });
  }

  return parsed.sort((a, b) => b.score - a.score);
}

function distanceToScore(distance: number): number {
  return 1 / (1 + Math.log1p(Math.max(0, distance)));
}

function deduplicateAdjacentChunks(results: DocResult[]): DocResult[] {
  const deduped: DocResult[] = [];

  for (const result of results) {
    const existingIndex = deduped.findIndex(
      (item) =>
        item.filePath === result.filePath &&
        Math.abs(item.chunkIndex - result.chunkIndex) <= 1
    );

    if (existingIndex === -1) {
      deduped.push(result);
      continue;
    }

    if (result.score > deduped[existingIndex].score) {
      deduped[existingIndex] = result;
    }
  }

  return deduped.sort((a, b) => b.score - a.score);
}

export function formatDocResults(results: DocResult[]): string {
  if (results.length === 0) {
    return "No docs indexed. Run: infimium index";
  }

  return results
    .map(
      (result, index) =>
        `[${index + 1}] ${result.filePath} (chunk ${result.chunkIndex} · score ${result.score.toFixed(2)})\n${result.content}`
    )
    .join("\n\n---\n\n");
}

export async function runQueryLocalDocs(
  options: LocalDocsSearchOptions,
  query: string,
  topK: number
): Promise<string> {
  try {
    const search = new LocalDocsSearch(options);
    const results = await search.search(query, topK);
    return formatDocResults(results);
  } catch (error: unknown) {
    if (error instanceof LocalDocsNotConfiguredError) {
      return error.message;
    }

    if (error instanceof LocalDocsEmptyError) {
      return error.message;
    }

    if (error instanceof LocalDocsDegradedError) {
      return `${error.message}\nTip: Check Ollama status with 'infimium doctor' or run 'ollama serve'.`;
    }

    if (error instanceof LocalDocsUnavailableError) {
      return error.details
        ? `${error.message}\nTip: Run 'infimium doctor' to diagnose issues.`
        : error.message;
    }

    const message = error instanceof Error ? error.message : String(error);
    return `Local docs search failed: ${message}`;
  }
}
