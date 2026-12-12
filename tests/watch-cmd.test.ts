import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ProjectMemoryStore } from "../src/memory/project-memory.js";

const runIndexForPathsMock = vi.fn();
const runIndexForProjectMock = vi.fn();

vi.mock("../src/cli/index-cmd.js", () => ({
  runIndexForPaths: runIndexForPathsMock,
  runIndexForProject: runIndexForProjectMock
}));

async function waitForIndexCall(timeoutMs = 5_000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (runIndexForPathsMock.mock.calls.length === 0) {
    if (Date.now() > deadline) {
      throw new Error("Timed out waiting for the watcher to trigger an index");
    }
    await delay(10);
  }
}

describe("auto-index watcher", () => {
  let tempDir: string;
  let codebasePath: string;
  const savedEnv = { ...process.env };

  beforeEach(async () => {
    vi.clearAllMocks();
    vi.useFakeTimers();
    tempDir = await mkdtemp(join(tmpdir(), "infimium-watch-"));
    codebasePath = join(tempDir, "repo");
    await mkdir(codebasePath, { recursive: true });
    await writeFile(join(codebasePath, "index.ts"), "export const one = 1;\n", "utf8");
    process.env = {
      ...savedEnv,
      CODEBASE_PATH: codebasePath,
      LOCAL_DOCS_PATH: "",
      INFIMIUM_DATA_DIR: join(tempDir, "data"),
      OLLAMA_HOST: "http://localhost:11434"
    };
  });

  afterEach(async () => {
    vi.useRealTimers();
    process.env = { ...savedEnv };
    await rm(tempDir, { recursive: true, force: true });
  });

  it("runs index after a new indexable file appears", async () => {
    vi.useRealTimers();
    const { startAutoIndex } = await import("../src/cli/watch-cmd.js");
    const handle = await startAutoIndex({
      scanIntervalMs: 50,
      debounceMs: 25
    });

    await writeFile(join(codebasePath, "new-file.ts"), "export const two = 2;\n", "utf8");
    await waitForIndexCall();

    expect(runIndexForPathsMock).toHaveBeenCalledOnce();
    handle.stop();
  });

  it("supports manual runNow", async () => {
    const { startAutoIndex } = await import("../src/cli/watch-cmd.js");
    const handle = await startAutoIndex({
      scanIntervalMs: 10_000
    });

    await handle.runNow();

    expect(runIndexForPathsMock).toHaveBeenCalledOnce();
    handle.stop();
  });

  it("does not re-index configured roots as separate projects", async () => {
    const docsPath = join(tempDir, "docs");
    await mkdir(docsPath, { recursive: true });
    await writeFile(join(docsPath, "guide.md"), "# Guide\n", "utf8");
    process.env.LOCAL_DOCS_PATH = docsPath;
    const store = new ProjectMemoryStore();
    try {
      store.remember({ projectPath: docsPath, summary: "Docs project" });
    } finally {
      store.close();
    }

    const { startAutoIndex } = await import("../src/cli/watch-cmd.js");
    const handle = await startAutoIndex({ scanIntervalMs: 10_000 });
    await handle.runNow();
    handle.stop();

    expect(runIndexForPathsMock).toHaveBeenCalledOnce();
    expect(runIndexForProjectMock).not.toHaveBeenCalledWith(docsPath);
    expect(runIndexForProjectMock).not.toHaveBeenCalledWith(codebasePath);
  });
});
