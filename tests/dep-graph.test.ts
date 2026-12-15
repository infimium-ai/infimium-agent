import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { DepGraphBuilder } from "../src/indexer/dep-graph.js";
import {
  DepGraphTool,
  formatDepGraphResult,
  runDepGraph
} from "../src/tools/dep-graph.js";

const fixturesPath = join(dirname(fileURLToPath(import.meta.url)), "fixtures", "property");
const calcFilePath = join(fixturesPath, "services", "property", "calc.ts");

function fakeClient() {
  return {
    getOrCreateCollection: vi.fn().mockResolvedValue({
      get: vi.fn().mockResolvedValue({
        metadatas: [
          {
            name: "calcPropertyValue",
            filePath: calcFilePath,
            lineStart: 1
          }
        ]
      })
    })
  };
}

describe("dep graph", () => {
  let tempDir: string;
  let sqlitePath: string;

  beforeEach(async () => {
    tempDir = await mkdtemp(join(tmpdir(), "infimium-dep-graph-"));
    sqlitePath = join(tempDir, "infimium.db");
  });

  afterEach(async () => {
    await rm(tempDir, { recursive: true, force: true });
  });

  it("finds files that import a symbol definition", async () => {
    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(fixturesPath);
    builder.close();

    const tool = new DepGraphTool({ sqlitePath, codebasePath: fixturesPath });
    const result = tool.query("calcPropertyValue");
    tool.close();

    expect(result.definedIn).toBe(calcFilePath);
    expect(result.importedBy.some((filePath) => filePath.endsWith("api/routes/listing.ts"))).toBe(true);
    expect(result.importedBy.some((filePath) => filePath.endsWith("utils/tax.ts"))).toBe(true);
    expect(result.calledBy.map((call) => call.symbol)).toEqual(
      expect.arrayContaining(["getListingPrice", "estimatePropertyTax"])
    );
  });

  it("returns an empty graph for unknown symbols", async () => {
    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(fixturesPath);
    builder.close();

    const tool = new DepGraphTool({ sqlitePath, codebasePath: fixturesPath });
    const result = tool.query("unknownSymbol");
    tool.close();

    expect(result).toEqual({
      symbol: "unknownSymbol",
      definedIn: null,
      importedBy: [],
      imports: [],
      calledBy: [],
      calls: [],
      routes: []
    });
  });

  it("maps HTTP routes to their handler symbols", async () => {
    const appRoot = join(tempDir, "api-app");
    await mkdir(appRoot, { recursive: true });
    const routePath = join(appRoot, "routes.ts");
    await writeFile(
      routePath,
      [
        "const app = createApp();",
        "export function listUsers(): string { return 'users'; }",
        "app.get('/users', listUsers);"
      ].join("\n"),
      "utf8"
    );

    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(appRoot);
    builder.close();

    const tool = new DepGraphTool({ sqlitePath, codebasePath: appRoot });
    const result = tool.query("listUsers");
    tool.close();

    expect(result.routes).toEqual([
      expect.objectContaining({ method: "GET", path: "/users", filePath: routePath })
    ]);
  });

  it("resolves TypeScript source files imported with .js specifiers", async () => {
    const sourceRoot = join(tempDir, "source");
    const srcDir = join(sourceRoot, "src");
    const commandsDir = join(srcDir, "commands");
    await mkdir(commandsDir, { recursive: true });
    await writeFile(
      join(srcDir, "index.ts"),
      'import { runDoctorCommand } from "./commands/doctor.js";\nexport function main() { return runDoctorCommand(); }\n',
      "utf8"
    );
    await writeFile(
      join(commandsDir, "doctor.ts"),
      'export function runDoctorCommand(): string { return "ok"; }\n',
      "utf8"
    );

    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(sourceRoot);
    builder.close();

    const tool = new DepGraphTool({ sqlitePath, codebasePath: sourceRoot });
    const result = tool.query("runDoctorCommand");
    tool.close();

    expect(result.definedIn).toBe(join(commandsDir, "doctor.ts"));
    expect(result.importedBy).toContain(join(srcDir, "index.ts"));
  });

  it("resolves relative and package imports in a Flutter project", async () => {
    const flutterRoot = join(tempDir, "flutter-app");
    const servicesDir = join(flutterRoot, "lib", "services");
    await mkdir(servicesDir, { recursive: true });
    await writeFile(join(flutterRoot, "pubspec.yaml"), "name: sample_app\n", "utf8");
    await writeFile(
      join(flutterRoot, "lib", "main.dart"),
      "import 'package:sample_app/services/notifications.dart';\nvoid main() {}\n",
      "utf8"
    );
    const notificationsPath = join(servicesDir, "notifications.dart");
    await writeFile(
      notificationsPath,
      "class NotificationService {\n  void initialize() {}\n}\n",
      "utf8"
    );

    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(flutterRoot);
    builder.close();

    const tool = new DepGraphTool({ sqlitePath, codebasePath: flutterRoot });
    const result = tool.query("NotificationService");
    tool.close();

    expect(result.definedIn).toBe(notificationsPath);
    expect(result.importedBy).toContain(join(flutterRoot, "lib", "main.dart"));
  });

  it("preserves cross-project Dart imports when each workspace root is rebuilt", async () => {
    const workspaceRoot = join(tempDir, "workspace");
    const appRoot = join(workspaceRoot, "app");
    const sharedRoot = join(workspaceRoot, "shared");
    await mkdir(join(appRoot, "lib"), { recursive: true });
    await mkdir(join(sharedRoot, "lib"), { recursive: true });
    await writeFile(join(appRoot, "pubspec.yaml"), "name: product_app\n", "utf8");
    await writeFile(join(sharedRoot, "pubspec.yaml"), "name: shared_models\n", "utf8");
    await writeFile(
      join(workspaceRoot, "infimium.workspace.json"),
      JSON.stringify({
        name: "Product",
        projects: [
          { id: "app", path: "./app", dependsOn: ["shared"] },
          { id: "shared", path: "./shared" }
        ]
      }),
      "utf8"
    );
    const appEntryPath = join(appRoot, "lib", "main.dart");
    const sharedModelPath = join(sharedRoot, "lib", "model.dart");
    await writeFile(
      appEntryPath,
      "import 'package:shared_models/model.dart';\nvoid main() { SharedModel(); }\n",
      "utf8"
    );
    await writeFile(sharedModelPath, "class SharedModel {}\n", "utf8");

    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(appRoot);
    await builder.buildGraph(sharedRoot);
    builder.close();

    const tool = new DepGraphTool({ sqlitePath, codebasePath: appRoot });
    const result = tool.query("SharedModel");
    tool.close();

    expect(result.definedIn).toBe(sharedModelPath);
    expect(result.importedBy).toContain(appEntryPath);
  });

  it("does not leak graph rows from unrelated indexed projects with the same symbol name", async () => {
    const appRoot = join(tempDir, "app");
    const otherRoot = join(tempDir, "other");
    await mkdir(join(appRoot, "lib"), { recursive: true });
    await mkdir(join(otherRoot, "src"), { recursive: true });
    const appMain = join(appRoot, "lib", "main.dart");
    const otherIndex = join(otherRoot, "src", "index.ts");
    await writeFile(appMain, "void main() { runApp(); }\nvoid runApp() {}\n", "utf8");
    await writeFile(otherIndex, "export function main() { return startServer(); }\nfunction startServer() {}\n", "utf8");

    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(appRoot);
    await builder.buildGraph(otherRoot);
    builder.close();

    const tool = new DepGraphTool({ sqlitePath, codebasePath: appRoot });
    const result = tool.query("main");
    tool.close();
    const output = formatDepGraphResult(result, appRoot);

    expect(result.calls.map((call) => call.filePath)).toEqual([appMain]);
    expect(output).toContain("lib/main.dart");
    expect(output).not.toContain(otherRoot);
    expect(output).not.toContain("/Users/");
  });

  it("extracts Supabase Edge Function routes and renders compact symbol and project graphs", async () => {
    const appRoot = join(tempDir, "supabase-app");
    const edgeDir = join(appRoot, "supabase", "functions", "verify-payment");
    await mkdir(edgeDir, { recursive: true });
    const edgePath = join(edgeDir, "index.ts");
    await writeFile(
      edgePath,
      [
        "Deno.serve(async (_req: Request) => {",
        "  return new Response('verified');",
        "});"
      ].join("\n"),
      "utf8"
    );

    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(appRoot);
    builder.close();

    const compactSymbol = runDepGraph("edge:verify-payment", {
      sqlitePath,
      codebasePath: appRoot,
      format: "compact",
      maxItems: 5
    });
    expect(compactSymbol).toContain("symbol: edge:verify-payment");
    expect(compactSymbol).toContain("/functions/v1/verify-payment (supabase-edge)");

    const compactProject = runDepGraph("*", {
      sqlitePath,
      codebasePath: appRoot,
      scope: "project",
      maxItems: 10
    });
    expect(compactProject).toContain("project_graph: files=1 symbols=1 edges=0 routes=1");
    expect(compactProject).toContain("supabase/functions/verify-payment/index.ts");
    expect(compactProject).toContain("/functions/v1/verify-payment");
  });

  it("scopes project dep-graph strictly to the target project without leaking sibling workspace projects", async () => {
    const workspaceRoot = join(tempDir, "desktop-ws");
    const appA = join(workspaceRoot, "flexx-app");
    const appB = join(workspaceRoot, "thewlpens");
    await mkdir(join(appA, "lib"), { recursive: true });
    await mkdir(join(appB, "src"), { recursive: true });
    await writeFile(
      join(workspaceRoot, "infimium.workspace.json"),
      JSON.stringify({
        name: "Desktop",
        projects: [
          { id: "flexx-app", path: "./flexx-app" },
          { id: "thewlpens", path: "./thewlpens" }
        ]
      }),
      "utf8"
    );
    await writeFile(join(appA, "lib", "main.dart"), "void main() {}\n", "utf8");
    await writeFile(
      join(appB, "src", "server.ts"),
      "const app = createApp();\nexport function health() {}\napp.get('/health', health);\n",
      "utf8"
    );

    const builder = new DepGraphBuilder(fakeClient(), sqlitePath);
    await builder.buildGraph(appA);
    await builder.buildGraph(appB);
    builder.close();

    const projectGraph = runDepGraph("*", {
      sqlitePath,
      codebasePath: appA,
      scope: "project",
      maxItems: 20
    });

    expect(projectGraph).toContain("project_graph: files=1 symbols=1 edges=0 routes=0");
    expect(projectGraph).toContain("lib/main.dart");
    expect(projectGraph).not.toContain("thewlpens");
    expect(projectGraph).not.toContain("/health");
  });
});
