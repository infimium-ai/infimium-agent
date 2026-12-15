import { realpathSync } from "node:fs";
import { homedir } from "node:os";
import { resolve } from "node:path";

import { loadConfigEnvironment } from "./env.js";

/**
 * Normalize on-disk casing on case-insensitive filesystems (macOS / Windows)
 * without rewriting intentional symlinks (e.g. /var -> /private/var).
 */
export function canonicalizePathCase(inputPath: string): string {
  const resolvedPath = resolve(inputPath);
  if (process.platform !== "darwin" && process.platform !== "win32") {
    return resolvedPath;
  }

  try {
    const nativePath = realpathSync.native(resolvedPath);
    if (nativePath.toLowerCase() === resolvedPath.toLowerCase()) {
      return nativePath;
    }
    if (
      process.platform === "darwin" &&
      nativePath.startsWith("/private/") &&
      nativePath.slice("/private".length).toLowerCase() === resolvedPath.toLowerCase()
    ) {
      return nativePath.slice("/private".length);
    }
  } catch {
    // Path may not exist yet; keep resolvedPath.
  }

  return resolvedPath;
}

export function dataPath(fileName: string): string {
  loadConfigEnvironment();
  const baseDir = process.env.INFIMIUM_DATA_DIR?.trim() || resolve(homedir(), ".infimium", "data");

  return resolve(baseDir, fileName);
}

export function resolveProjectPath(explicitProjectPath?: string | null): string {
  loadConfigEnvironment();
  const baseDir =
    explicitProjectPath?.trim() ||
    process.env.CODEBASE_PATH?.trim() ||
    process.env.LOCAL_DOCS_PATH?.trim();

  return canonicalizePathCase(baseDir ? resolve(baseDir) : process.cwd());
}
