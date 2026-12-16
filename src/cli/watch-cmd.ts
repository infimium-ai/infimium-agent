import { existsSync, watch, type FSWatcher } from "node:fs";
import { stat } from "node:fs/promises";
import { createRequire } from "node:module";
import { resolve } from "node:path";

import { glob } from "glob";

import { loadConfig } from "../config.js";
import {
  CODE_FILE_GLOB,
  createProjectFilePolicy,
  DOC_FILE_GLOB,
  filterProjectFiles,
  MOBILE_AND_PROJECT_CONFIG_GLOBS
} from "../indexer/project-files.js";
import { ProjectMemoryStore } from "../memory/project-memory.js";
import { dataPath } from "../paths.js";
import { runIndexForPaths, runIndexForProject } from "./index-cmd.js";

const require = createRequire(import.meta.url);
const DEFAULT_SCAN_INTERVAL_MS = 5_000;
const DEFAULT_DEBOUNCE_MS = 2_000;

export type WatchIndexOptions = {
  once?: boolean;
  scanIntervalMs?: number;
  debounceMs?: number;
  checkStaleOnStart?: boolean;
  onLog?: (message: string) => void;
};

export type WatchIndexHandle = {
  stop(): void;
  runNow(): Promise<void>;
};

export async function runWatchCommand(args: string[] = process.argv.slice(3)): Promise<void> {
  const parsed = parseWatchArgs(args);
  const handle = await startAutoIndex({
    scanIntervalMs: parsed.scanIntervalMs,
    debounceMs: parsed.debounceMs,
    onLog: console.log
  });

  if (parsed.once) {
    await handle.runNow();
    handle.stop();
    return;
  }

  console.log("Infimium auto-index running. Press Ctrl+C to stop.");
  await new Promise(() => {});
}

export async function startAutoIndex(options: WatchIndexOptions = {}): Promise<WatchIndexHandle> {
  const config = loadConfig({ requireSearchApiKey: false });
  const onLog = options.onLog ?? (() => undefined);
  const getRoots = (): string[] => {
    const store = new ProjectMemoryStore();
    try {
      return [
        config.localDocsPath,
        config.codebasePath,
        ...store.getKnownProjectPaths()
      ]
        .filter((path): path is string => Boolean(path))
        .map((path) => resolve(path))
        .filter(unique);
    } finally {
      store.close();
    }
  };
  const initialRoots = getRoots();

  if (initialRoots.length === 0) {
    throw new Error("Missing LOCAL_DOCS_PATH or CODEBASE_PATH. Add one to your .env file.");
  }

  let previousFingerprint = await readFingerprint(initialRoots);
  let stopped = false;
  let indexing = false;
  let pending = false;
  let debounceTimer: NodeJS.Timeout | null = null;

  const runNow = async (): Promise<void> => {
    if (indexing) {
      pending = true;
      return;
    }

    indexing = true;
    try {
      const roots = getRoots();
      const configuredCodebasePath = config.codebasePath ? resolve(config.codebasePath) : null;
      onLog("Auto-index: changes detected, indexing...");
      await runIndexForPaths(config, {
        localDocsPath: config.localDocsPath,
        codebasePath: config.codebasePath
      });
      for (const root of roots) {
        if (root !== configuredCodebasePath) {
          await runIndexForProject(root);
        }
      }
      previousFingerprint = await readFingerprint(roots);
      onLog("Auto-index: complete.");
    } catch (error: unknown) {
      const message = error instanceof Error ? error.message : String(error);
      onLog(`Auto-index failed: ${message}`);
    } finally {
      indexing = false;
      if (pending && !stopped) {
        pending = false;
        void runNow();
      }
    }
  };

  const scheduleIndex = (): void => {
    if (debounceTimer) {
      clearTimeout(debounceTimer);
    }

    debounceTimer = setTimeout(() => {
      void runNow();
    }, options.debounceMs ?? DEFAULT_DEBOUNCE_MS);
    debounceTimer.unref?.();
  };

  const scan = async (): Promise<void> => {
    if (stopped || indexing) {
      return;
    }

    const nextFingerprint = await readFingerprint(getRoots());
    if (nextFingerprint !== previousFingerprint) {
      previousFingerprint = nextFingerprint;
      scheduleIndex();
    }
  };

  const interval = setInterval(() => {
    void scan();
  }, options.scanIntervalMs ?? DEFAULT_SCAN_INTERVAL_MS);
  interval.unref?.();

  const watchers = startFsWatchers(initialRoots, () => {
    void scan();
  });

  if (options.checkStaleOnStart) {
    void hasStaleOrUnindexedFiles(initialRoots)
      .then((stale) => {
        if (stale && !stopped) {
          onLog("Auto-index: detected unindexed or modified files on startup, scheduling catch-up index...");
          scheduleIndex();
        }
      })
      .catch(() => undefined);
  }

  return {
    stop(): void {
      stopped = true;
      clearInterval(interval);
      for (const watcher of watchers) {
        try {
          watcher.close();
        } catch {
          // Ignore already-closed watcher errors during shutdown.
        }
      }
      if (debounceTimer) {
        clearTimeout(debounceTimer);
      }
    },
    runNow
  };
}

function startFsWatchers(roots: string[], onChange: () => void): FSWatcher[] {
  const watchers: FSWatcher[] = [];
  for (const root of roots) {
    if (!existsSync(root)) {
      continue;
    }
    try {
      const watcher = watch(root, { recursive: true }, () => {
        onChange();
      });
      watcher.on("error", () => undefined);
      watcher.unref?.();
      watchers.push(watcher);
    } catch {
      // Recursive fs.watch is not supported on all platforms/filesystems; polling remains active.
    }
  }
  return watchers;
}

async function hasStaleOrUnindexedFiles(roots: string[]): Promise<boolean> {
  const codeDbPath = dataPath("infimium_code.db");
  if (!existsSync(codeDbPath)) {
    const codeFiles = await findCodeFilesForRoots(roots);
    return codeFiles.length > 0;
  }

  const codeFiles = await findCodeFilesForRoots(roots);
  if (codeFiles.length === 0) {
    return false;
  }

  const { DatabaseSync } = require("node:sqlite") as typeof import("node:sqlite");
  const db = new DatabaseSync(codeDbPath, { readOnly: true });
  try {
    const tableExists = db
      .prepare("SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'indexed_code_files'")
      .get();
    if (!tableExists) {
      return true;
    }

    const rows = db
      .prepare("SELECT file_path, indexed_at FROM indexed_code_files")
      .all() as Array<{ file_path?: unknown; indexed_at?: unknown }>;
    const indexedByPath = new Map<string, number>();
    for (const row of rows) {
      if (typeof row.file_path === "string" && typeof row.indexed_at === "number") {
        indexedByPath.set(resolve(row.file_path), row.indexed_at);
      }
    }

    for (const filePath of codeFiles) {
      const indexedAt = indexedByPath.get(resolve(filePath));
      if (indexedAt === undefined) {
        return true;
      }
      const fileStat = await stat(filePath).catch(() => null);
      if (fileStat && fileStat.mtimeMs > indexedAt + 1_000) {
        return true;
      }
    }

    return false;
  } finally {
    db.close();
  }
}

async function findCodeFilesForRoots(roots: string[]): Promise<string[]> {
  const matches = await Promise.all(
    roots.map(async (root) => {
      const policy = await createProjectFilePolicy(root);
      const rootMatches = await glob(CODE_FILE_GLOB, {
        cwd: root,
        absolute: true,
        nodir: true,
        ignore: [
          ...policy.globIgnorePatterns,
          "**/*.test.ts",
          "**/*.spec.ts"
        ]
      });
      return filterProjectFiles(rootMatches, policy);
    })
  );
  return [...new Set(matches.flat())];
}

function unique(value: string, index: number, array: string[]): boolean {
  return array.indexOf(value) === index;
}

async function readFingerprint(roots: string[]): Promise<string> {
  const files = await findIndexableFiles(roots);
  const entries = await Promise.all(
    files.map(async (filePath) => {
      const fileStat = await stat(filePath).catch(() => null);
      if (!fileStat) {
        return null;
      }

      return `${filePath}:${Math.trunc(fileStat.mtimeMs)}:${fileStat.size}`;
    })
  );

  return entries
    .filter((entry): entry is string => entry !== null)
    .sort((a, b) => a.localeCompare(b))
    .join("\n");
}

async function findIndexableFiles(roots: string[]): Promise<string[]> {
  const matches = await Promise.all(
    roots.map(async (root) => {
      const policy = await createProjectFilePolicy(root);
      const rootMatches = await glob(
        [CODE_FILE_GLOB, DOC_FILE_GLOB, ...MOBILE_AND_PROJECT_CONFIG_GLOBS],
        {
          cwd: root,
          absolute: true,
          nodir: true,
          ignore: [
            ...policy.globIgnorePatterns,
            "**/*.test.ts",
            "**/*.spec.ts",
            "**/context/layer.md"
          ]
        }
      );
      return filterProjectFiles([...new Set(rootMatches)], policy);
    })
  );

  return [...new Set(matches.flat())];
}

function parseWatchArgs(args: string[]): {
  once: boolean;
  scanIntervalMs: number;
  debounceMs: number;
} {
  let once = false;
  let scanIntervalMs = DEFAULT_SCAN_INTERVAL_MS;
  let debounceMs = DEFAULT_DEBOUNCE_MS;

  for (let index = 0; index < args.length; index += 1) {
    const arg = args[index];

    if (arg === "--once") {
      once = true;
      continue;
    }

    if (arg === "--interval") {
      scanIntervalMs = Number(readFlagValue(args, index, "--interval")) * 1000;
      if (!Number.isFinite(scanIntervalMs) || scanIntervalMs <= 0) {
        throw new Error("--interval must be a positive number of seconds");
      }
      index += 1;
      continue;
    }

    if (arg === "--debounce") {
      debounceMs = Number(readFlagValue(args, index, "--debounce")) * 1000;
      if (!Number.isFinite(debounceMs) || debounceMs <= 0) {
        throw new Error("--debounce must be a positive number of seconds");
      }
      index += 1;
      continue;
    }

    throw new Error(`Unknown watch argument: ${arg}`);
  }

  return {
    once,
    scanIntervalMs,
    debounceMs
  };
}

function readFlagValue(args: string[], index: number, flag: string): string {
  const value = args[index + 1];
  if (!value || value.startsWith("--")) {
    throw new Error(`${flag} requires a value`);
  }

  return value;
}
