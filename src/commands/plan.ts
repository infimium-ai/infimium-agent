import { writeFile } from "node:fs/promises";
import { isAbsolute, relative, resolve } from "node:path";

import { loadConfig } from "../config.js";
import { ProjectMemoryStore } from "../memory/project-memory.js";
import { IMPLEMENTATION_PLAN_PROMPT } from "../prompts/plan-prompt.js";
import { DepGraphTool, type DepGraphResult } from "../tools/dep-graph.js";
import { CodeSearchTool, type CodeResult } from "../tools/semantic-code-search.js";

const DEFAULT_PLAN_MODEL = "llama3.1";
const DEFAULT_TOP_K = 5;
const DEFAULT_MAX_CONTEXT_TOKENS = 6_000;
const CHARS_PER_TOKEN = 4;
const MAX_SNIPPET_CHARS = 320;
const MAX_EDGE_PATHS_PER_SYMBOL = 12;

type PlanCliArgs = {
  task: string;
  dryRun: boolean;
  writePlan: boolean;
  outputPath: string;
  topK: number;
  language?: string;
  maxContextTokens?: number;
};

export type PlanResult = {
  task: string;
  dryRun: boolean;
  context: PlanContext;
  planText?: string;
  writtenPath?: string;
};

export type PlanContext = {
  codeResults: CodeResult[];
  dependencies: DepGraphResult[];
};

export type PlanOptions = {
  task: string;
  dryRun?: boolean;
  writePlan?: boolean;
  outputPath?: string;
  topK?: number;
  language?: string;
  maxContextTokens?: number;
  codebasePath?: string | null;
  ollamaHost?: string;
  planModel?: string;
  recordMemory?: boolean;
  searcher?: CodeSearcher;
  depGraph?: DepGraphQuerier;
  llmClient?: PlanLlmClient;
};

type CodeSearcher = {
  search(query: string, language: string | undefined, topK: number): Promise<CodeResult[]>;
};

type DepGraphQuerier = {
  query(symbolName: string): DepGraphResult;
  close?(): void;
};

type PlanLlmClient = {
  generate(prompt: string, model: string, ollamaHost: string): Promise<string>;
};

type OllamaGenerateResponse = {
  response?: unknown;
};

export async function runPlanCommand(args: string[] = process.argv.slice(3)): Promise<void> {
  try {
    const parsed = parsePlanCliArgs(args);
    const config = loadConfig({ requireSearchApiKey: false });
    const result = await createPlan({
      task: parsed.task,
      dryRun: parsed.dryRun,
      writePlan: parsed.writePlan,
      outputPath: parsed.outputPath,
      topK: parsed.topK,
      language: parsed.language,
      maxContextTokens: parsed.maxContextTokens,
      codebasePath: config.codebasePath ?? process.cwd(),
      ollamaHost: config.ollamaHost,
      planModel: readPlanModel()
    });

    console.log(formatPlanResult(result, config.codebasePath ?? process.cwd()));
  } catch (error: unknown) {
    console.error(formatPlanError(error));
    process.exitCode = 1;
  }
}

export async function createPlan(options: PlanOptions): Promise<PlanResult> {
  const task = options.task.trim();
  if (!task) {
    throw new Error("Missing task. Usage: infimium plan \"add rate limiting to auth endpoint\"");
  }

  const codebasePath = options.codebasePath ?? process.cwd();
  const ollamaHost = normalizeBaseUrl(options.ollamaHost ?? "http://localhost:11434");
  const topK = options.topK ?? DEFAULT_TOP_K;
  const searcher =
    options.searcher ??
    new CodeSearchTool({
      codebasePath,
      ollamaHost
    });
  const depGraph =
    options.depGraph ??
    new DepGraphTool({
      codebasePath
    });

  try {
    const context = await retrievePlanContext({
      task,
      topK,
      language: options.language,
      searcher,
      depGraph
    });

    if (options.dryRun) {
      if (options.recordMemory ?? true) {
        rememberPlanEvent({
          codebasePath,
          task,
          dryRun: true
        });
      }

      return {
        task,
        dryRun: true,
        context
      };
    }

    const prompt = buildPlanPrompt(task, context, codebasePath, options.maxContextTokens);
    const llmClient = options.llmClient ?? new OllamaPlanClient();
    const planText = await llmClient.generate(prompt, options.planModel ?? readPlanModel(), ollamaHost);
    const result: PlanResult = {
      task,
      dryRun: false,
      context,
      planText
    };

    if (options.writePlan) {
      const outputPath = resolvePlanOutputPath(options.outputPath ?? "plan.md", codebasePath);
      await writeFile(outputPath, formatPlanMarkdown(result, codebasePath), "utf8");
      result.writtenPath = outputPath;
    }

    if (options.recordMemory ?? true) {
      rememberPlanEvent({
        codebasePath,
        task,
        writtenPath: result.writtenPath,
        dryRun: false
      });
    }

    return result;
  } finally {
    depGraph.close?.();
  }
}

export async function runPlanTool(
  options: Omit<PlanOptions, "writePlan"> & { writePlan?: boolean }
): Promise<string> {
  try {
    const result = await createPlan(options);
    return formatPlanResult(result, options.codebasePath ?? process.cwd());
  } catch (error: unknown) {
    return formatPlanError(error);
  }
}

export function formatPlanError(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error);
  const lowerMessage = message.toLowerCase();
  const missingPlanModelCommand = message.match(/run:\s*(ollama\s+pull\s+[\w.:/-]+)/i)?.[1];

  if (lowerMessage.includes("ollama plan generation failed") && missingPlanModelCommand) {
    return [
      "Plan failed: Ollama is missing the local plan-generation model.",
      `Fix: ${missingPlanModelCommand}`,
      "Then: npx infimium plan \"add a simple health check endpoint\""
    ].join("\n");
  }

  if (
    lowerMessage.includes("fetch failed") ||
    lowerMessage.includes("econnrefused") ||
    lowerMessage.includes("ollama")
  ) {
    return [
      "Plan failed: semantic retrieval or plan generation could not reach Ollama.",
      "Fix: ollama serve",
      "Then: ollama pull nomic-embed-text"
    ].join("\n");
  }

  if (
    lowerMessage.includes("vector index") ||
    lowerMessage.includes("connection refused") ||
    lowerMessage.includes("failed to connect")
  ) {
    return [
      "Plan failed: semantic code context could not be read from the embedded index.",
      "Fix: npx infimium index"
    ].join("\n");
  }

  if (lowerMessage.includes("code not indexed") || lowerMessage.includes("not indexed")) {
    return ["Plan failed: code has not been indexed yet.", "Fix: npx infimium index"].join("\n");
  }

  return `Plan failed: ${message}`;
}

export function buildPlanPrompt(
  task: string,
  context: PlanContext,
  codebasePath: string,
  maxContextTokens: number = DEFAULT_MAX_CONTEXT_TOKENS
): string {
  const maxChars = Math.max(2_000, Math.trunc(maxContextTokens) * CHARS_PER_TOKEN);
  const compactContext = packContextWithinBudget(context, codebasePath, maxChars);

  return [
    IMPLEMENTATION_PLAN_PROMPT,
    "",
    "Task:",
    task,
    "",
    "Retrieved repository context:",
    compactContext
  ].join("\n");
}

export function formatPlanResult(result: PlanResult, codebasePath: string): string {
  if (result.dryRun) {
    return [
      "Infimium plan dry run",
      `Task: ${result.task}`,
      "",
      formatRetrievedContext(result.context, codebasePath),
      "",
      "LLM call skipped. Run without --dry-run to generate the implementation plan."
    ].join("\n");
  }

  return [
    "Infimium plan",
    `Task: ${result.task}`,
    result.writtenPath ? `Plan written to: ${result.writtenPath}` : null,
    "",
    result.planText ?? ""
  ]
    .filter((line): line is string => line !== null)
    .join("\n");
}

export function formatPlanMarkdown(result: PlanResult, codebasePath: string): string {
  return [
    `# Infimium plan`,
    "",
    `Task: ${result.task}`,
    "",
    "## Retrieved context",
    "",
    formatRetrievedContext(result.context, codebasePath),
    "",
    "## Plan",
    "",
    result.planText ?? "Dry run: no plan generated."
  ].join("\n");
}

function parsePlanCliArgs(args: string[]): PlanCliArgs {
  const taskParts: string[] = [];
  let dryRun = false;
  let writePlan = false;
  let outputPath = "plan.md";
  let topK = DEFAULT_TOP_K;
  let language: string | undefined;
  let maxContextTokens: number | undefined;

  for (let index = 0; index < args.length; index += 1) {
    const arg = args[index];

    if (arg === "--dry-run") {
      dryRun = true;
      continue;
    }

    if (arg === "--write") {
      writePlan = true;
      continue;
    }

    if (arg === "--output") {
      outputPath = readFlagValue(args, index, "--output");
      index += 1;
      continue;
    }

    if (arg === "--top-k") {
      topK = Number(readFlagValue(args, index, "--top-k"));
      if (!Number.isInteger(topK) || topK <= 0) {
        throw new Error("--top-k must be a positive integer");
      }
      index += 1;
      continue;
    }

    if (arg === "--language") {
      language = readFlagValue(args, index, "--language");
      index += 1;
      continue;
    }

    if (arg === "--max-tokens") {
      maxContextTokens = Number(readFlagValue(args, index, "--max-tokens"));
      if (!Number.isInteger(maxContextTokens) || maxContextTokens < 500) {
        throw new Error("--max-tokens must be an integer >= 500");
      }
      index += 1;
      continue;
    }

    taskParts.push(arg);
  }

  return {
    task: taskParts.join(" ").trim(),
    dryRun,
    writePlan,
    outputPath,
    topK,
    language,
    maxContextTokens
  };
}

function readFlagValue(args: string[], index: number, flag: string): string {
  const value = args[index + 1];
  if (!value || value.startsWith("--")) {
    throw new Error(`${flag} requires a value`);
  }

  return value;
}

function resolvePlanOutputPath(outputPath: string, codebasePath: string): string {
  return isAbsolute(outputPath) ? resolve(outputPath) : resolve(codebasePath, outputPath);
}

async function retrievePlanContext(args: {
  task: string;
  topK: number;
  language?: string;
  searcher: CodeSearcher;
  depGraph: DepGraphQuerier;
}): Promise<PlanContext> {
  const codeResults = await args.searcher.search(args.task, args.language, args.topK);
  const dependencies = codeResults.map((result) => args.depGraph.query(result.name));

  return {
    codeResults,
    dependencies
  };
}

function formatRetrievedContext(context: PlanContext, codebasePath: string): string {
  const files = context.codeResults.map((result, index) =>
    [
      `[${index + 1}] ${displayPath(result.filePath, codebasePath)}:${result.lineStart}-${result.lineEnd}`,
      `Symbol: ${result.name} (${result.language}, score ${result.score.toFixed(2)})`,
      `Summary: ${collapseWhitespace(result.snippet)}`
    ].join("\n")
  );

  const dependencies = context.dependencies.map((dependency) =>
    [
      `Symbol: ${dependency.symbol}`,
      `Defined in: ${dependency.definedIn ? displayPath(dependency.definedIn, codebasePath) : "Not found"}`,
      `Imported by: ${formatPathList(dependency.importedBy, codebasePath)}`,
      `Imports: ${formatPathList(dependency.imports, codebasePath)}`
    ].join("\n")
  );

  return [
    "Retrieved code summaries:",
    files.length > 0 ? files.join("\n\n") : "No code results found.",
    "",
    "Relevant dependency edges:",
    dependencies.length > 0 ? dependencies.join("\n\n") : "No dependency edges found."
  ].join("\n");
}

function packContextWithinBudget(
  context: PlanContext,
  codebasePath: string,
  maxChars: number
): string {
  const fullText = formatRetrievedContext(context, codebasePath);
  if (fullText.length <= maxChars) {
    return fullText;
  }

  const lines: string[] = ["Retrieved code summaries:"];
  let usedChars = lines[0].length;
  let omittedCode = 0;

  for (const [index, result] of context.codeResults.entries()) {
    const snippet = collapseWhitespace(result.snippet);
    const boundedSnippet =
      snippet.length > MAX_SNIPPET_CHARS ? `${snippet.slice(0, MAX_SNIPPET_CHARS - 3)}...` : snippet;
    const entry = [
      `[${index + 1}] ${displayPath(result.filePath, codebasePath)}:${result.lineStart}-${result.lineEnd}`,
      `Symbol: ${result.name} (${result.language}, score ${result.score.toFixed(2)})`,
      `Summary: ${boundedSnippet}`
    ].join("\n");

    // Reserve at least 35% of budget for dependency edges.
    if (usedChars + entry.length + 2 > Math.floor(maxChars * 0.65) && index > 0) {
      omittedCode += 1;
      continue;
    }
    lines.push("", entry);
    usedChars += entry.length + 2;
  }

  if (omittedCode > 0) {
    const note = `... (+${omittedCode} additional code summaries omitted to stay within token budget)`;
    lines.push("", note);
    usedChars += note.length + 2;
  }

  lines.push("", "Relevant dependency edges:");
  usedChars += 28;
  let omittedDeps = 0;

  for (const dependency of context.dependencies) {
    const entry = [
      `Symbol: ${dependency.symbol}`,
      `Defined in: ${dependency.definedIn ? displayPath(dependency.definedIn, codebasePath) : "Not found"}`,
      `Imported by: ${formatPathList(dependency.importedBy, codebasePath, MAX_EDGE_PATHS_PER_SYMBOL)}`,
      `Imports: ${formatPathList(dependency.imports, codebasePath, MAX_EDGE_PATHS_PER_SYMBOL)}`
    ].join("\n");

    if (usedChars + entry.length + 2 > maxChars - 120) {
      omittedDeps += 1;
      continue;
    }
    lines.push("", entry);
    usedChars += entry.length + 2;
  }

  if (omittedDeps > 0) {
    lines.push("", `... (+${omittedDeps} dependency entries omitted to stay within token budget)`);
  }

  return lines.join("\n");
}

function formatPathList(
  paths: string[],
  codebasePath: string,
  maxItems?: number
): string {
  if (paths.length === 0) {
    return "None";
  }

  const displayed = paths.map((filePath) => displayPath(filePath, codebasePath));
  if (maxItems && displayed.length > maxItems) {
    const remaining = displayed.length - maxItems;
    return `${displayed.slice(0, maxItems).join(", ")} (+${remaining} more)`;
  }

  return displayed.join(", ");
}

function displayPath(filePath: string, codebasePath: string): string {
  const relativePath = relative(codebasePath, filePath);
  return relativePath && !relativePath.startsWith("..") ? relativePath : filePath;
}

function collapseWhitespace(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

function readPlanModel(): string {
  return (
    process.env.INFIMIUM_PLAN_MODEL?.trim() ||
    process.env.OLLAMA_PLAN_MODEL?.trim() ||
    process.env.OLLAMA_MODEL?.trim() ||
    DEFAULT_PLAN_MODEL
  );
}

function rememberPlanEvent(args: {
  codebasePath: string;
  task: string;
  writtenPath?: string;
  dryRun: boolean;
}): void {
  const store = new ProjectMemoryStore();
  try {
    store.remember({
      projectPath: args.codebasePath,
      eventType: "plan",
      summary: args.dryRun
        ? `Retrieved planning context for: ${args.task}`
        : `Generated implementation plan for: ${args.task}`,
      currentTask: args.task,
      lastPlanPath: args.writtenPath
    });
  } finally {
    store.close();
  }
}

function normalizeBaseUrl(value: string): string {
  const withProtocol = value.includes("://") ? value : `http://${value}`;
  return withProtocol.replace(/\/+$/, "");
}

class OllamaPlanClient implements PlanLlmClient {
  async generate(prompt: string, model: string, ollamaHost: string): Promise<string> {
    const response = await fetch(`${ollamaHost}/api/generate`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({
        model,
        prompt,
        stream: false
      })
    });

    if (!response.ok) {
      throw new Error(
        `Ollama plan generation failed with HTTP ${response.status}. Run: ollama pull ${model}`
      );
    }

    const body = (await response.json()) as OllamaGenerateResponse;
    if (typeof body.response !== "string" || !body.response.trim()) {
      throw new Error("Ollama plan generation returned an empty response");
    }

    return body.response.trim();
  }
}
