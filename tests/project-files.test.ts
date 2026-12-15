import { mkdir, mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { DocIndexer } from "../src/indexer/doc-indexer.js";
import {
  createProjectFilePolicy,
  isSupportedDocOrConfigFile
} from "../src/indexer/project-files.js";

describe("project file policy", () => {
  let projectPath: string;

  beforeEach(async () => {
    projectPath = await mkdtemp(join(tmpdir(), "infimium-policy-"));
  });

  afterEach(async () => {
    await rm(projectPath, { recursive: true, force: true });
  });

  it("detects Flutter and blocks generated platform artifacts", async () => {
    await writeFile(join(projectPath, "pubspec.yaml"), "name: sample\n", "utf8");
    const policy = await createProjectFilePolicy(projectPath);

    expect(policy.kind).toBe("flutter");
    expect(policy.isIgnored(join(projectPath, "lib", "main.dart"))).toBe(false);
    expect(policy.isIgnored(join(projectPath, "build", "ios", "Runner.app", "Info.plist"))).toBe(true);
    expect(policy.isIgnored(join(projectPath, "ios", "Pods", "Razorpay.framework", "Razorpay"))).toBe(true);
    expect(policy.isIgnored(join(projectPath, ".dart_tool", "package_config.json"))).toBe(true);
    expect(policy.isIgnored(join(projectPath, "pubspec.lock"))).toBe(true);
  });

  it("combines gitignore and infimium-specific rules", async () => {
    await mkdir(join(projectPath, "generated"), { recursive: true });
    await writeFile(join(projectPath, ".gitignore"), "cache/\n", "utf8");
    await writeFile(join(projectPath, ".infimiumignore"), "generated/\n", "utf8");
    const policy = await createProjectFilePolicy(projectPath);

    expect(policy.isIgnored(join(projectPath, "cache", "state.txt"))).toBe(true);
    expect(policy.isIgnored(join(projectPath, "generated", "client.ts"))).toBe(true);
    expect(policy.isIgnored(join(projectPath, "src", "client.ts"))).toBe(false);
  });

  it("accepts canonical file paths when the project root is a symlink", async () => {
    const targetPath = join(projectPath, "target");
    const linkedPath = join(projectPath, "linked-project");
    const sourcePath = join(targetPath, "src", "index.ts");
    await mkdir(join(targetPath, "src"), { recursive: true });
    await writeFile(sourcePath, "export const ready = true;\n", "utf8");
    await symlink(targetPath, linkedPath, "dir");

    const policy = await createProjectFilePolicy(linkedPath);

    expect(policy.isIgnored(sourcePath)).toBe(false);
  });

  it("indexes mobile and Supabase config files while excluding generated artifacts", async () => {
    await mkdir(join(projectPath, "android", "app", "src", "main"), { recursive: true });
    await mkdir(join(projectPath, "ios", "Runner"), { recursive: true });
    await mkdir(join(projectPath, "ios", "Pods", "SomePod"), { recursive: true });
    await mkdir(join(projectPath, "supabase"), { recursive: true });
    await mkdir(join(projectPath, "web"), { recursive: true });

    await writeFile(join(projectPath, "pubspec.yaml"), "name: sample_app\ndependencies:\n  flutter:\n    sdk: flutter\n", "utf8");
    await writeFile(join(projectPath, "android", "app", "src", "main", "AndroidManifest.xml"), "<manifest package=\"com.example.app\"/>\n", "utf8");
    await writeFile(join(projectPath, "android", "app", "build.gradle"), "android { compileSdk 34 }\n", "utf8");
    await writeFile(join(projectPath, "ios", "Runner", "Info.plist"), "<plist><dict><key>CFBundleName</key><string>Sample</string></dict></plist>\n", "utf8");
    await writeFile(join(projectPath, "ios", "Pods", "SomePod", "Info.plist"), "<plist/>\n", "utf8");
    await writeFile(join(projectPath, "supabase", "config.toml"), "[api]\nport = 54321\n", "utf8");
    await writeFile(
      join(projectPath, "web", "index.html"),
      '<!DOCTYPE html><html><head><title>Flexx</title><meta name="description" content="Flexx web app"><link rel="manifest" href="manifest.json"></head><body><script src="flutter_bootstrap.js" async></script></body></html>\n',
      "utf8"
    );

    expect(isSupportedDocOrConfigFile(join(projectPath, "pubspec.yaml"))).toBe(true);
    expect(isSupportedDocOrConfigFile(join(projectPath, "ios", "Runner", "Info.plist"))).toBe(true);
    expect(isSupportedDocOrConfigFile(join(projectPath, "supabase", "config.toml"))).toBe(true);

    const upsertedPaths: string[] = [];
    const collection = {
      delete: vi.fn().mockResolvedValue(undefined),
      upsert: vi.fn().mockImplementation(async (args: { metadatas: Array<{ filePath: string }> }) => {
        upsertedPaths.push(...args.metadatas.map((m) => m.filePath));
      })
    };
    const fakeVectors = {
      getOrCreateCollection: vi.fn().mockResolvedValue(collection)
    };
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof fetch>().mockResolvedValue({
        ok: true,
        status: 200,
        json: async () => ({ embedding: [0.1, 0.2, 0.3] })
      } as Response)
    );

    try {
      const indexer = new DocIndexer(
        { ollamaHost: "http://ollama.test" },
        fakeVectors as never,
        join(projectPath, "docs.db")
      );
      const stats = await indexer.indexDirectory(projectPath);
      indexer.close();

      expect(stats.filesIndexed).toBe(6);
      expect(upsertedPaths.some((p) => p.endsWith("pubspec.yaml"))).toBe(true);
      expect(upsertedPaths.some((p) => p.endsWith("AndroidManifest.xml"))).toBe(true);
      expect(upsertedPaths.some((p) => p.endsWith("build.gradle"))).toBe(true);
      expect(upsertedPaths.some((p) => p.endsWith("ios/Runner/Info.plist"))).toBe(true);
      expect(upsertedPaths.some((p) => p.endsWith("supabase/config.toml"))).toBe(true);
      expect(upsertedPaths.some((p) => p.endsWith("web/index.html"))).toBe(true);
      expect(upsertedPaths.some((p) => p.includes("ios/Pods"))).toBe(false);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
