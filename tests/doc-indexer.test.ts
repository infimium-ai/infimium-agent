import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { DocIndexer } from "../src/indexer/doc-indexer.js";

describe("DocIndexer", () => {
  let tempDir: string;

  beforeEach(async () => {
    tempDir = await mkdtemp(join(tmpdir(), "infimium-doc-indexer-"));
  });

  afterEach(async () => {
    vi.unstubAllGlobals();
    await rm(tempDir, { recursive: true, force: true });
  });

  it("bounds Ollama embedding requests with a timeout", async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ embedding: [0.1, 0.2, 0.3] })
    } as Response);
    vi.stubGlobal("fetch", fetchMock);

    const collection = {
      delete: vi.fn().mockResolvedValue(undefined),
      upsert: vi.fn().mockResolvedValue(undefined)
    };
    const vectorClient = {
      getOrCreateCollection: vi.fn().mockResolvedValue(collection)
    };

    await writeFile(join(tempDir, "guide.md"), "Infimium setup guide text.", "utf8");

    const indexer = new DocIndexer(
      { ollamaHost: "http://localhost:11434" },
      vectorClient as never,
      join(tempDir, "docs.db")
    );
    let stats;
    try {
      stats = await indexer.indexDirectory(tempDir);
    } finally {
      indexer.close();
    }

    expect(stats.filesIndexed).toBe(1);
    expect(fetchMock).toHaveBeenCalled();
    for (const call of fetchMock.mock.calls) {
      expect(call[1]?.signal).toBeInstanceOf(AbortSignal);
    }
  });
});
