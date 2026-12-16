import { Server } from "@modelcontextprotocol/sdk/server/index.js";
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import {
  CallToolRequestSchema,
  ListToolsRequestSchema
} from "@modelcontextprotocol/sdk/types.js";
import { z } from "zod";
import { startAutoIndex } from "./cli/watch-cmd.js";
import { loadConfig } from "./config.js";
import {
  resolveMemoryProjectPath,
  runGetContextTool,
  runProjectMemoryTool
} from "./commands/memory.js";
import { runPlanTool } from "./commands/plan.js";
import { startContextLayerAutoWriter } from "./memory/context-layer.js";
import { runInfimiumUpdateTool, type InfimiumUpdateArgs } from "./commands/infimium-update.js";
import { startMemoryUpdateWorker } from "./memory/update-memory.js";
import { resolveProjectPath } from "./paths.js";
import { trackFirstToolCall, trackTelemetry, trackToolCall } from "./telemetry.js";
import { runDepGraph } from "./tools/dep-graph.js";
import { expandSymbol } from "./tools/expand-symbol.js";
import { runFetchUrl } from "./tools/fetch-url.js";
import {
  INFIMIUM_ISSUE_CATEGORIES,
  INFIMIUM_ISSUE_SEVERITIES,
  runInfimiumIssueTool,
  type InfimiumIssueArgs
} from "./tools/infimium-issue.js";
import { DEFAULT_OLLAMA_HOST, runQueryLocalDocs } from "./tools/query-local-docs.js";
import { runSemanticCodeSearch } from "./tools/semantic-code-search.js";
import { formatShellResult, runShell } from "./tools/shell.js";
import { runWebSearch } from "./tools/web-search.js";

type ToolResponse = {
  content: Array<{
    type: "text";
    text: string;
  }>;
};

type JsonSchema = {
  type: "object";
  properties: Record<string, unknown>;
  required?: string[];
  additionalProperties: false;
};

type ToolDefinition = {
  name: string;
  description: string;
  inputSchema: JsonSchema;
  schema: z.ZodType<unknown>;
};

type WebSearchArguments = {
  query: string;
  max_results?: number;
};

type FetchUrlArguments = {
  url: string;
  extract?: "text" | "markdown";
};

type ShellArguments = {
  command: string;
  cwd?: string;
  timeout?: number;
};

type QueryLocalDocsArguments = {
  query: string;
  top_k?: number;
  project_path?: string;
};

type SemanticCodeSearchArguments = {
  query: string;
  language?: string;
  top_k?: number;
  project_path?: string;
};

type ExpandSymbolArguments = {
  symbol_name: string;
  file_path?: string;
  project_path?: string;
};

type DepGraphArguments = {
  symbol_name?: string;
  scope?: "symbol" | "project";
  format?: "detailed" | "compact";
  max_items?: number;
  project_path?: string;
};

type PlanArguments = {
  task: string;
  dry_run?: boolean;
  write_plan?: boolean;
  output_path?: string;
  top_k?: number;
  language?: string;
  max_context_tokens?: number;
  project_path?: string;
};

type ProjectMemoryArguments = {
  action: "resume" | "remember" | "complete" | "search" | "ledger" | "supersede";
  note?: string;
  task?: string;
  event_type?: "note" | "progress" | "decision" | "blocker" | "index" | "plan";
  limit?: number;
  project_path?: string;
  query?: string;
  key?: string;
  value?: string;
  category?: "decision" | "rule" | "quirk" | "blocker";
  use_model?: boolean;
};

type GetContextArguments = {
  refresh?: boolean;
  limit?: number;
  format?: "yaml" | "json";
  project_path?: string;
};

const toolDefinitions = [
  {
    name: "infimium_update",
    description: "On user request, refresh episodic project memory and its handoff graph, or start/stop/status automatic memory updates. Not a package upgrade. Explicit project_path is recommended.",
    schema: z.object({
      action: z.enum(["refresh", "start", "stop", "status"]).default("refresh"),
      project_path: z.string().optional(),
      note: z.string().trim().min(1).max(2000).optional(),
      task: z.string().trim().min(1).max(2000).optional(),
      handoff: z.string().trim().min(1).max(2000).optional(),
      files: z.array(z.string().min(1)).max(10).optional(),
      interval_seconds: z.number().int().min(10).max(86400).optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        action: { type: "string", enum: ["refresh", "start", "stop", "status"], default: "refresh" },
        project_path: { type: "string" },
        note: { type: "string", minLength: 1, maxLength: 2000 },
        task: { type: "string", minLength: 1, maxLength: 2000 },
        handoff: { type: "string", minLength: 1, maxLength: 2000 },
        files: { type: "array", items: { type: "string" }, maxItems: 10 },
        interval_seconds: { type: "integer", minimum: 10, maximum: 86400, default: 300 }
      },
      additionalProperties: false
    }
  },
  {
    name: "hello_infimium",
    description: "Health probe for the Infimium MCP server.",
    schema: z.object({}),
    inputSchema: {
      type: "object",
      properties: {},
      additionalProperties: false
    }
  },
  {
    name: "web_search",
    description: "Search the web for current information.",
    schema: z.object({
      query: z.string(),
      max_results: z.number().int().positive().default(5).optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        query: { type: "string" },
        max_results: { type: "number", default: 5 }
      },
      required: ["query"],
      additionalProperties: false
    }
  },
  {
    name: "fetch_url",
    description: "Fetch a URL and extract readable content.",
    schema: z.object({
      url: z.string().url(),
      extract: z.enum(["text", "markdown"]).default("markdown").optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        url: { type: "string" },
        extract: {
          type: "string",
          enum: ["text", "markdown"],
          default: "markdown"
        }
      },
      required: ["url"],
      additionalProperties: false
    }
  },
  {
    name: "query_local_docs",
    description: "Query indexed local documentation.",
    schema: z.object({
      query: z.string(),
      top_k: z.number().int().positive().default(5).optional(),
      project_path: z.string().optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        query: { type: "string" },
        top_k: { type: "number", default: 5 },
        project_path: { type: "string" }
      },
      required: ["query"],
      additionalProperties: false
    }
  },
  {
    name: "semantic_code_search",
    description: "Search code semantically and return compact symbol signatures.",
    schema: z.object({
      query: z.string(),
      language: z.string().optional(),
      top_k: z.number().int().positive().default(5).optional(),
      project_path: z.string().optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        query: { type: "string" },
        language: { type: "string" },
        top_k: { type: "number", default: 5 },
        project_path: { type: "string" }
      },
      required: ["query"],
      additionalProperties: false
    }
  },
  {
    name: "expand_symbol",
    description: "Load the full implementation of one symbol returned by semantic_code_search.",
    schema: z.object({
      symbol_name: z.string(),
      file_path: z.string().optional(),
      project_path: z.string().optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        symbol_name: { type: "string" },
        file_path: { type: "string" },
        project_path: { type: "string" }
      },
      required: ["symbol_name"],
      additionalProperties: false
    }
  },
  {
    name: "dep_graph",
    description:
      "Inspect dependency relationships for a symbol, or pass scope='project' (or symbol_name='*') for a compact whole-project node/edge/route graph (~2-5 KB).",
    schema: z.object({
      symbol_name: z.string().optional(),
      scope: z.enum(["symbol", "project"]).optional(),
      format: z.enum(["detailed", "compact"]).optional(),
      max_items: z.number().int().positive().max(100).optional(),
      project_path: z.string().optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        symbol_name: { type: "string" },
        scope: { type: "string", enum: ["symbol", "project"] },
        format: { type: "string", enum: ["detailed", "compact"] },
        max_items: { type: "integer", minimum: 1, maximum: 100, default: 30 },
        project_path: { type: "string" }
      },
      additionalProperties: false
    }
  },
  {
    name: "shell",
    description: "Run an allowlisted shell command.",
    schema: z.object({
      command: z.string(),
      cwd: z.string().optional(),
      timeout: z.number().int().positive().default(30).optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        command: { type: "string" },
        cwd: { type: "string" },
        timeout: { type: "number", default: 30 }
      },
      required: ["command"],
      additionalProperties: false
    }
  },
  {
    name: "plan",
    description: "Generate a grounded implementation plan for the current repository.",
    schema: z.object({
      task: z.string(),
      dry_run: z.boolean().default(false).optional(),
      write_plan: z.boolean().default(false).optional(),
      output_path: z.string().default("plan.md").optional(),
      top_k: z.number().int().positive().default(5).optional(),
      language: z.string().optional(),
      max_context_tokens: z.number().int().min(500).max(32000).optional(),
      project_path: z.string().optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        task: { type: "string" },
        dry_run: { type: "boolean", default: false },
        write_plan: { type: "boolean", default: false },
        output_path: { type: "string", default: "plan.md" },
        top_k: { type: "number", default: 5 },
        language: { type: "string" },
        max_context_tokens: { type: "integer", minimum: 500, maximum: 32000, default: 6000 },
        project_path: { type: "string" }
      },
      required: ["task"],
      additionalProperties: false
    }
  },
  {
    name: "project_memory",
    description:
      "Manage compact project memory across chats, agents, and IDEs: remember active work, complete and archive sessions, search history, or update durable rules.",
    schema: z.object({
      action: z.enum(["resume", "remember", "complete", "search", "ledger", "supersede"]).default("resume"),
      note: z.string().optional(),
      task: z.string().optional(),
      event_type: z
        .enum(["note", "progress", "decision", "blocker", "index", "plan"])
        .default("note")
        .optional(),
      limit: z.number().int().positive().default(8).optional(),
      project_path: z.string().optional(),
      query: z.string().optional(),
      key: z.string().optional(),
      value: z.string().optional(),
      category: z.enum(["decision", "rule", "quirk", "blocker"]).optional(),
      use_model: z.boolean().default(true).optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        action: {
          type: "string",
          enum: ["resume", "remember", "complete", "search", "ledger", "supersede"],
          default: "resume"
        },
        note: { type: "string" },
        task: { type: "string" },
        event_type: {
          type: "string",
          enum: ["note", "progress", "decision", "blocker", "index", "plan"],
          default: "note"
        },
        limit: { type: "number", default: 8 },
        project_path: { type: "string" },
        query: { type: "string" },
        key: { type: "string" },
        value: { type: "string" },
        category: {
          type: "string",
          enum: ["decision", "rule", "quirk", "blocker"]
        },
        use_model: { type: "boolean", default: true }
      },
      additionalProperties: false
    }
  },
  {
    name: "get_context",
    description:
      "Read stored YAML repo overview, task, episodic memory graph and handoff without rescanning. Answer overview questions only when asked. Use refresh=true only when the user requests updated filesystem context; otherwise disclose missing/stale context.",
    schema: z.object({
      refresh: z.boolean().default(false).optional(),
      limit: z.number().int().positive().default(8).optional(),
      format: z.enum(["yaml", "json"]).default("yaml").optional(),
      project_path: z.string().optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        refresh: { type: "boolean", default: false },
        limit: { type: "number", default: 8 },
        format: {
          type: "string",
          enum: ["yaml", "json"],
          default: "yaml"
        },
        project_path: { type: "string" }
      },
      additionalProperties: false
    }
  },
  {
    name: "infimium_issue",
    description:
      "Raise any user-defined issue, bug report, feature request, enhancement, question, or feedback directly through the AI agent. Stages locally, attaches safe non-sensitive version/OS diagnostics, generates a pre-filled GitHub issue URL, and submits directly to GitHub when credentials or gh CLI auth are available (or list staged issues with action=list).",
    schema: z.object({
      action: z.enum(["create", "list"]).default("create"),
      title: z.string().trim().min(1).max(200).optional(),
      description: z.string().trim().min(1).max(10000).optional(),
      category: z.enum(INFIMIUM_ISSUE_CATEGORIES).default("bug").optional(),
      severity: z.enum(INFIMIUM_ISSUE_SEVERITIES).optional(),
      steps_to_reproduce: z.string().trim().min(1).max(4000).optional(),
      expected_behavior: z.string().trim().min(1).max(2000).optional(),
      actual_behavior: z.string().trim().min(1).max(2000).optional(),
      labels: z.array(z.string().trim().min(1).max(50)).max(10).optional(),
      repository: z.string().trim().min(3).max(120).optional(),
      include_diagnostics: z.boolean().default(true).optional(),
      dry_run: z.boolean().default(false).optional(),
      limit: z.number().int().positive().max(50).default(10).optional()
    }),
    inputSchema: {
      type: "object",
      properties: {
        action: { type: "string", enum: ["create", "list"], default: "create" },
        title: { type: "string", minLength: 1, maxLength: 200 },
        description: { type: "string", minLength: 1, maxLength: 10000 },
        category: {
          type: "string",
          enum: [...INFIMIUM_ISSUE_CATEGORIES],
          default: "bug"
        },
        severity: { type: "string", enum: [...INFIMIUM_ISSUE_SEVERITIES] },
        steps_to_reproduce: { type: "string", minLength: 1, maxLength: 4000 },
        expected_behavior: { type: "string", minLength: 1, maxLength: 2000 },
        actual_behavior: { type: "string", minLength: 1, maxLength: 2000 },
        labels: { type: "array", items: { type: "string", minLength: 1, maxLength: 50 }, maxItems: 10 },
        repository: { type: "string", minLength: 3, maxLength: 120 },
        include_diagnostics: { type: "boolean", default: true },
        dry_run: { type: "boolean", default: false },
        limit: { type: "integer", minimum: 1, maximum: 50, default: 10 }
      },
      additionalProperties: false
    }
  }
] satisfies ToolDefinition[];

function findTool(name: string): ToolDefinition | undefined {
  return toolDefinitions.find((tool) => tool.name === name);
}

function textResponse(text: string): ToolResponse {
  return {
    content: [
      {
        type: "text",
        text
      }
    ]
  };
}

function placeholderResponse(name: string): ToolResponse {
  return textResponse(`Tool ${name} not yet implemented`);
}

function isMissingApiKeyError(error: unknown): boolean {
  return (
    error instanceof Error &&
    error.message === "Missing SEARCH_API_KEY. Add it to your .env file."
  );
}

async function handleFetchUrl(args: FetchUrlArguments): Promise<ToolResponse> {
  const text = await runFetchUrl(args.url, args.extract ?? "markdown");

  return textResponse(text);
}

function readLocalDocsPath(): string | null {
  return process.env.LOCAL_DOCS_PATH?.trim() || null;
}

function readCodebasePath(): string | null {
  return process.env.CODEBASE_PATH?.trim() || null;
}

function readOllamaHost(): string {
  return process.env.OLLAMA_HOST?.trim() || DEFAULT_OLLAMA_HOST;
}

async function handleQueryLocalDocs(args: QueryLocalDocsArguments): Promise<ToolResponse> {
  const localDocsPath = args.project_path
    ? resolveProjectPath(args.project_path)
    : readLocalDocsPath();
  const text = await runQueryLocalDocs(
    {
      localDocsPath,
      ollamaHost: readOllamaHost()
    },
    args.query,
    args.top_k ?? 5
  );

  return textResponse(text);
}

async function handleSemanticCodeSearch(
  args: SemanticCodeSearchArguments
): Promise<ToolResponse> {
  const projectPath = args.project_path
    ? resolveProjectPath(args.project_path)
    : resolveMemoryProjectPath(readCodebasePath(), true);
  const text = await runSemanticCodeSearch(
    {
      codebasePath: projectPath,
      ollamaHost: readOllamaHost()
    },
    args.query,
    args.language,
    args.top_k ?? 5
  );

  return textResponse(text);
}

function handleDepGraph(args: DepGraphArguments): ToolResponse {
  const projectPath = args.project_path
    ? resolveProjectPath(args.project_path)
    : resolveMemoryProjectPath(readCodebasePath(), true);
  return textResponse(
    runDepGraph(args.symbol_name ?? "*", {
      codebasePath: projectPath,
      scope: args.scope,
      format: args.format,
      maxItems: args.max_items
    })
  );
}

function handleExpandSymbol(args: ExpandSymbolArguments): ToolResponse {
  const projectPath = args.project_path
    ? resolveProjectPath(args.project_path)
    : resolveMemoryProjectPath(readCodebasePath(), true);
  return textResponse(
    expandSymbol({
      codebasePath: projectPath,
      symbolName: args.symbol_name,
      filePath: args.file_path
    })
  );
}

async function handleShell(args: ShellArguments): Promise<ToolResponse> {
  const result = await runShell(
    loadConfig({ requireSearchApiKey: false }),
    args.command,
    args.cwd,
    args.timeout ?? 30
  );

  return textResponse(formatShellResult(result));
}

async function handlePlan(args: PlanArguments): Promise<ToolResponse> {
  const config = loadConfig({ requireSearchApiKey: false });
  const codebasePath = args.project_path
    ? resolveProjectPath(args.project_path)
    : resolveMemoryProjectPath(config.codebasePath, true);
  const text = await runPlanTool({
    task: args.task,
    dryRun: args.dry_run ?? false,
    writePlan: args.write_plan ?? false,
    outputPath: args.output_path ?? "plan.md",
    topK: args.top_k ?? 5,
    language: args.language,
    maxContextTokens: args.max_context_tokens,
    codebasePath,
    ollamaHost: config.ollamaHost
  });

  return textResponse(text);
}

async function handleProjectMemory(args: ProjectMemoryArguments): Promise<ToolResponse> {
  return textResponse(await runProjectMemoryTool(args));
}

async function handleGetContext(args: GetContextArguments): Promise<ToolResponse> {
  return textResponse(await runGetContextTool(args));
}

async function handleWebSearch(args: WebSearchArguments): Promise<ToolResponse> {
  try {
    const text = await runWebSearch(
      loadConfig(),
      args.query,
      args.max_results ?? 5
    );

    return textResponse(text);
  } catch (error: unknown) {
    if (isMissingApiKeyError(error)) {
      return textResponse("Search unavailable: missing API key");
    }

    const message = error instanceof Error ? error.message : String(error);
    return textResponse(`Search failed: ${message}`);
  }
}

export function createServer(): Server {
  const server = new Server(
    {
      name: "infimium",
      version: "0.5.14"
    },
    {
      capabilities: {
        tools: {}
      }
    }
  );

  server.setRequestHandler(ListToolsRequestSchema, async () => ({
    tools: toolDefinitions.map(({ name, description, inputSchema }) => ({
      name,
      description,
      inputSchema
    }))
  }));

  server.setRequestHandler(CallToolRequestSchema, async (request) => {
    const tool = findTool(request.params.name);

    if (!tool) {
      throw new Error(`Unknown tool: ${request.params.name}`);
    }

    const parsedArgs = tool.schema.parse(request.params.arguments ?? {});
    void trackFirstToolCall(tool.name);
    void trackToolCall(tool.name);

    if (tool.name === "hello_infimium") {
      return textResponse("hey-dude");
    }

    if (tool.name === "infimium_update") {
      return textResponse(await runInfimiumUpdateTool(parsedArgs as InfimiumUpdateArgs));
    }

    if (tool.name === "infimium_issue") {
      return textResponse(await runInfimiumIssueTool(parsedArgs as InfimiumIssueArgs));
    }

    if (tool.name === "web_search") {
      return handleWebSearch(parsedArgs as WebSearchArguments);
    }

    if (tool.name === "fetch_url") {
      return handleFetchUrl(parsedArgs as FetchUrlArguments);
    }

    if (tool.name === "query_local_docs") {
      return handleQueryLocalDocs(parsedArgs as QueryLocalDocsArguments);
    }

    if (tool.name === "semantic_code_search") {
      return handleSemanticCodeSearch(parsedArgs as SemanticCodeSearchArguments);
    }

    if (tool.name === "expand_symbol") {
      return handleExpandSymbol(parsedArgs as ExpandSymbolArguments);
    }

    if (tool.name === "dep_graph") {
      return handleDepGraph(parsedArgs as DepGraphArguments);
    }

    if (tool.name === "shell") {
      return handleShell(parsedArgs as ShellArguments);
    }

    if (tool.name === "plan") {
      return handlePlan(parsedArgs as PlanArguments);
    }

    if (tool.name === "project_memory") {
      return await handleProjectMemory(parsedArgs as ProjectMemoryArguments);
    }

    if (tool.name === "get_context") {
      return handleGetContext(parsedArgs as GetContextArguments);
    }

    return placeholderResponse(tool.name);
  });

  return server;
}

export async function startServer(): Promise<void> {
  void trackTelemetry("serve_started").catch(() => undefined);
  const server = createServer();
  const transport = new StdioServerTransport();
  const config = loadConfig({ requireSearchApiKey: false });

  await server.connect(transport);

  const memoryUpdates = startMemoryUpdateWorker({ onError: (message) => console.error(message) });
  const previousOnClose = server.onclose;
  server.onclose = () => {
    previousOnClose?.();
    void memoryUpdates.stop();
  };

  let contextLayer: ReturnType<typeof startContextLayerAutoWriter> | null = null;
  try {
    contextLayer = startContextLayerAutoWriter({
      projectPath: resolveMemoryProjectPath(config.codebasePath, true),
      activateProject: false
    });
  } catch (error: unknown) {
    const message = error instanceof Error ? error.message : String(error);
    console.error(`Context writer disabled: ${message}`);
  }
  const autoIndex =
    process.env.INFIMIUM_AUTO_INDEX?.trim() === "false"
      ? null
      : await startAutoIndex({
          checkStaleOnStart: true,
          onLog: (message) => console.error(message)
        }).catch((error: unknown) => {
          const message = error instanceof Error ? error.message : String(error);
          console.error(`Auto-index disabled: ${message}`);
          return null;
        });

  process.once("exit", () => {
    contextLayer?.stop();
    autoIndex?.stop();
  });
}
