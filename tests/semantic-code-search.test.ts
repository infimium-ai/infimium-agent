import { afterEach, describe, expect, it, vi } from "vitest";
import { resolve } from "node:path";

import { runSemanticCodeSearch } from "../src/tools/semantic-code-search.js";

type FakeCollection = {
  count: ReturnType<typeof vi.fn>;
  query: ReturnType<typeof vi.fn>;
};

function embeddingResponse(): Response {
  return {
    ok: true,
    status: 200,
    json: async () => ({ embedding: [0.1, 0.2, 0.3] })
  } as Response;
}

function fakeClient(collection: FakeCollection) {
  return {
    getOrCreateCollection: vi.fn().mockResolvedValue(collection)
  };
}

describe("CodeSearchTool", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("formats semantic code results and applies a language filter", async () => {
    vi.stubGlobal("fetch", vi.fn<typeof fetch>().mockResolvedValue(embeddingResponse()));
    const collection = {
      count: vi.fn().mockResolvedValue(1),
      query: vi.fn().mockResolvedValue({
        documents: [["function calcPropertyValue() {\n  return 42;\n}"]],
        metadatas: [[{
          name: "calcPropertyValue",
          filePath: "services/property/calc.ts",
          lineStart: 142,
          lineEnd: 189,
          language: "typescript"
        }]],
        distances: [[0.06]]
      })
    };

    const output = await runSemanticCodeSearch(
      {
        codebasePath: "/code",
        ollamaHost: "http://ollama.test",
        vectorClient: fakeClient(collection)
      },
      "price calculation logic",
      "typescript",
      3
    );

    expect(output).toBe(
      "[1] calcPropertyValue() — services/property/calc.ts:142-189 (score: 0.94)\nfunction calcPropertyValue()"
    );
    expect(output).not.toContain("return 42");
    expect(collection.query).toHaveBeenCalledWith({
      queryEmbeddings: [[0.1, 0.2, 0.3]],
      nResults: 3,
      include: ["documents", "metadatas", "distances"],
      where: {
        $and: [
          { projectPath: { $eq: resolve("/code") } },
          { language: { $eq: "typescript" } }
        ]
      }
    });
  });

  it("keeps scores nonzero for vector distances above one", async () => {
    vi.stubGlobal("fetch", vi.fn<typeof fetch>().mockResolvedValue(embeddingResponse()));
    const collection = {
      count: vi.fn().mockResolvedValue(1),
      query: vi.fn().mockResolvedValue({
        documents: [["export function findContextLayer() {}"]],
        metadatas: [[{
          name: "findContextLayer",
          filePath: "src/context.ts",
          lineStart: 1,
          lineEnd: 1,
          language: "typescript"
        }]],
        distances: [[2]]
      })
    };

    const output = await runSemanticCodeSearch(
      {
        codebasePath: "/code",
        ollamaHost: "http://ollama.test",
        vectorClient: fakeClient(collection)
      },
      "context layer",
      undefined,
      1
    );

    expect(output).toContain("score: 0.48");
  });

  it("retries transient Ollama embedding failures before querying code", async () => {
    const fetchMock = vi.fn<typeof fetch>()
      .mockRejectedValueOnce(new Error("fetch failed"))
      .mockResolvedValueOnce(embeddingResponse());
    vi.stubGlobal("fetch", fetchMock);
    const collection = {
      count: vi.fn().mockResolvedValue(1),
      query: vi.fn().mockResolvedValue({
        documents: [["export function resilientSearch() {}"]],
        metadatas: [[{
          name: "resilientSearch",
          filePath: "src/search.ts",
          lineStart: 10,
          lineEnd: 12,
          language: "typescript"
        }]],
        distances: [[0.1]]
      })
    };

    const output = await runSemanticCodeSearch(
      {
        codebasePath: "/code",
        ollamaHost: "http://ollama.test",
        vectorClient: fakeClient(collection),
        retryConfig: {
          maxAttempts: 2,
          initialDelayMs: 0,
          maxDelayMs: 0,
          backoffMultiplier: 1
        }
      },
      "resilient search",
      undefined,
      1
    );

    expect(output).toContain("resilientSearch()");
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(collection.query).toHaveBeenCalledOnce();
  });

  it("returns the not configured message", async () => {
    const collection = {
      count: vi.fn(),
      query: vi.fn()
    };

    const output = await runSemanticCodeSearch(
      { codebasePath: null, vectorClient: fakeClient(collection) },
      "price calculation logic",
      undefined,
      5
    );

    expect(output).toBe("Add CODEBASE_PATH to your .env");
    expect(collection.count).not.toHaveBeenCalled();
  });

  it("returns the empty collection message without contacting Ollama", async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValue(embeddingResponse());
    vi.stubGlobal("fetch", fetchMock);
    const collection = {
      count: vi.fn().mockResolvedValue(0),
      query: vi.fn()
    };

    const output = await runSemanticCodeSearch(
      { codebasePath: "/code", vectorClient: fakeClient(collection) },
      "price calculation logic",
      undefined,
      5
    );

    expect(output).toBe("Code not indexed. Run: infimium index");
    expect(fetchMock).not.toHaveBeenCalled();
    expect(collection.query).not.toHaveBeenCalled();
  });

  it("returns the embedded vector store unavailable message", async () => {
    const chromaClient = {
      getOrCreateCollection: vi.fn().mockRejectedValue(new Error("ECONNREFUSED 127.0.0.1:8000"))
    };

    const output = await runSemanticCodeSearch(
      { codebasePath: "/code", vectorClient: chromaClient },
      "price calculation logic",
      undefined,
      5
    );

    expect(output).toBe("Code search unavailable. Embedded vector index could not be opened.");
  });

  it("caps oversized topK values and applies an embedding timeout", async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValue(embeddingResponse());
    vi.stubGlobal("fetch", fetchMock);
    const collection = {
      count: vi.fn().mockResolvedValue(1),
      query: vi.fn().mockResolvedValue({
        documents: [[]],
        metadatas: [[]],
        distances: [[]]
      })
    };

    await runSemanticCodeSearch(
      {
        codebasePath: "/code",
        ollamaHost: "http://ollama.test",
        vectorClient: fakeClient(collection)
      },
      "price calculation logic",
      undefined,
      10_000
    );

    expect(collection.query.mock.calls[0]?.[0].nResults).toBe(50);
    expect(fetchMock.mock.calls[0]?.[1]?.signal).toBeInstanceOf(AbortSignal);
  });
});
