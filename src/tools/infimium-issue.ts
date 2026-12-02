import { execFile } from "node:child_process";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { stringify } from "yaml";

import { loadConfigEnvironment } from "../env.js";
import { dataPath } from "../paths.js";

const execFileAsync = promisify(execFile);

export const DEFAULT_ISSUE_REPOSITORY = "infimium-ai/infimium-agent";
const GITHUB_API_BASE = "https://api.github.com";
const GITHUB_REQUEST_TIMEOUT_MS = 10_000;
const GH_CLI_TIMEOUT_MS = 1_500;
const MAX_NEW_ISSUE_URL_LENGTH = 7_500;
const REPOSITORY_PATTERN = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;

export const INFIMIUM_ISSUE_CATEGORIES = [
  "bug",
  "feature",
  "enhancement",
  "question",
  "feedback",
  "docs",
  "other"
] as const;

export const INFIMIUM_ISSUE_SEVERITIES = [
  "low",
  "medium",
  "high",
  "critical"
] as const;

export type InfimiumIssueCategory = (typeof INFIMIUM_ISSUE_CATEGORIES)[number];
export type InfimiumIssueSeverity = (typeof INFIMIUM_ISSUE_SEVERITIES)[number];
export type InfimiumIssueAction = "create" | "list";
export type InfimiumIssueStatus = "created" | "staged_local" | "dry_run";

export type InfimiumIssueArgs = {
  action?: InfimiumIssueAction;
  title?: string;
  description?: string;
  category?: InfimiumIssueCategory;
  severity?: InfimiumIssueSeverity;
  steps_to_reproduce?: string;
  expected_behavior?: string;
  actual_behavior?: string;
  labels?: string[];
  repository?: string;
  include_diagnostics?: boolean;
  dry_run?: boolean;
  limit?: number;
};

export type IssueDiagnostics = {
  infimiumVersion: string;
  nodeVersion: string;
  platform: string;
  arch: string;
};

export type InfimiumIssueRecord = {
  id: string;
  status: InfimiumIssueStatus;
  repository: string;
  category: InfimiumIssueCategory;
  severity: InfimiumIssueSeverity | null;
  title: string;
  description: string;
  labels: string[];
  markdownBody: string;
  newIssueUrl: string;
  issueNumber: number | null;
  issueUrl: string | null;
  submissionMethod: "github_api" | "none";
  submissionError: string | null;
  createdAt: string;
  diagnostics: IssueDiagnostics | null;
};

export type InfimiumIssueDependencies = {
  fetchImpl?: typeof fetch;
  resolveToken?: () => Promise<string | null>;
  issuesDir?: string;
  readVersion?: () => string;
};

const CATEGORY_LABEL_MAP: Record<InfimiumIssueCategory, string | null> = {
  bug: "bug",
  feature: "enhancement",
  enhancement: "enhancement",
  question: "question",
  feedback: "feedback",
  docs: "documentation",
  other: null
};

const CATEGORY_TITLE_MAP: Record<InfimiumIssueCategory, string> = {
  bug: "Bug Report",
  feature: "Feature Request",
  enhancement: "Enhancement",
  question: "Question",
  feedback: "Feedback",
  docs: "Documentation",
  other: "Issue"
};

/**
 * Raise an issue, feature request, enhancement, or feedback item on GitHub
 * with local staging fallback, or list locally staged/raised issue records.
 */
export async function runInfimiumIssueTool(
  args: InfimiumIssueArgs,
  deps: InfimiumIssueDependencies = {}
): Promise<string> {
  loadConfigEnvironment();
  const action: InfimiumIssueAction = args.action ?? "create";
  const issuesDir = deps.issuesDir ?? dataPath("issues");

  if (action === "list") {
    const limit = clampLimit(args.limit ?? 10);
    const records = await listLocalIssues(issuesDir, limit);
    return stringify({
      issuesDir,
      totalReturned: records.length,
      issues: records.map((record) => ({
        id: record.id,
        status: record.status,
        category: record.category,
        severity: record.severity,
        title: record.title,
        repository: record.repository,
        issueNumber: record.issueNumber,
        issueUrl: record.issueUrl ?? record.newIssueUrl,
        createdAt: record.createdAt
      }))
    });
  }

  return createIssue(args, issuesDir, deps);
}

async function createIssue(
  args: InfimiumIssueArgs,
  issuesDir: string,
  deps: InfimiumIssueDependencies
): Promise<string> {
  const repository = resolveRepository(args.repository);
  const category: InfimiumIssueCategory = args.category ?? "bug";
  const severity: InfimiumIssueSeverity | null = args.severity ?? null;
  const rawTitle = args.title?.trim() ?? "";
  const rawDescription = args.description?.trim() ?? "";

  if (!rawTitle && !rawDescription) {
    throw new Error("Provide a description (and optionally a title) to raise an issue.");
  }

  const description = rawDescription || rawTitle;
  const title = rawTitle || deriveTitleFromDescription(description);
  const labels = buildLabels(category, args.labels);
  const diagnostics =
    args.include_diagnostics === false
      ? null
      : collectSafeDiagnostics(deps.readVersion ?? readPackageVersion);

  const markdownBody = formatIssueMarkdownBody({
    category,
    severity,
    description,
    stepsToReproduce: args.steps_to_reproduce?.trim(),
    expectedBehavior: args.expected_behavior?.trim(),
    actualBehavior: args.actual_behavior?.trim(),
    diagnostics
  });

  const newIssueUrl = buildNewIssueUrl(repository, title, markdownBody, labels);
  const dryRun = args.dry_run === true;
  const id = randomUUID();
  const createdAt = new Date().toISOString();

  const record: InfimiumIssueRecord = {
    id,
    status: dryRun ? "dry_run" : "staged_local",
    repository,
    category,
    severity,
    title,
    description,
    labels,
    markdownBody,
    newIssueUrl,
    issueNumber: null,
    issueUrl: null,
    submissionMethod: "none",
    submissionError: null,
    createdAt,
    diagnostics
  };

  if (!dryRun) {
    await attemptGitHubSubmission(record, deps);
  }

  const { localRecordPath, localSaveError } = await persistLocalIssue(issuesDir, record);

  return stringify({
    status: record.status,
    repository: record.repository,
    category: record.category,
    severity: record.severity,
    title: record.title,
    labels: record.labels,
    issueNumber: record.issueNumber,
    issueUrl: record.issueUrl,
    newIssueUrl: record.newIssueUrl,
    localRecordPath,
    ...(localSaveError ? { localSaveError } : {}),
    ...(record.submissionError ? { submissionError: record.submissionError } : {}),
    nextStep: resolveNextStepMessage(record)
  });
}

function resolveNextStepMessage(record: InfimiumIssueRecord): string {
  if (record.status === "created" && record.issueUrl) {
    return `Issue #${record.issueNumber} created on GitHub: ${record.issueUrl}`;
  }

  if (record.status === "dry_run") {
    return "Dry run complete; issue was staged locally and not submitted to GitHub.";
  }

  if (record.submissionError) {
    return `Saved locally. Automatic GitHub submission failed (${record.submissionError}); open newIssueUrl to submit manually.`;
  }

  return "Saved locally. No GitHub token or authenticated `gh` CLI was found; open newIssueUrl or set GITHUB_TOKEN / run `gh auth login` to submit directly.";
}

async function attemptGitHubSubmission(
  record: InfimiumIssueRecord,
  deps: InfimiumIssueDependencies
): Promise<void> {
  const token = await (deps.resolveToken ?? resolveGitHubToken)();
  if (!token) {
    return;
  }

  const fetchImpl = deps.fetchImpl ?? fetch;
  const controller = new AbortController();
  const timeoutId = setTimeout(() => controller.abort(), GITHUB_REQUEST_TIMEOUT_MS);

  try {
    const response = await fetchImpl(`${GITHUB_API_BASE}/repos/${record.repository}/issues`, {
      method: "POST",
      headers: {
        Accept: "application/vnd.github+json",
        Authorization: `Bearer ${token}`,
        "X-GitHub-Api-Version": "2022-11-28",
        "Content-Type": "application/json",
        "User-Agent": `infimium-mcp/${record.diagnostics?.infimiumVersion ?? "unknown"}`
      },
      body: JSON.stringify({
        title: record.title,
        body: record.markdownBody,
        ...(record.labels.length > 0 ? { labels: record.labels } : {})
      }),
      signal: controller.signal
    });

    if (!response.ok) {
      record.submissionError = await extractGitHubError(response);
      return;
    }

    const payload = (await response.json()) as {
      number?: unknown;
      html_url?: unknown;
    };
    if (typeof payload.number !== "number" || typeof payload.html_url !== "string") {
      record.submissionError = "GitHub returned an unexpected response payload.";
      return;
    }

    record.status = "created";
    record.issueNumber = payload.number;
    record.issueUrl = payload.html_url;
    record.submissionMethod = "github_api";
  } catch (error: unknown) {
    record.submissionError = error instanceof Error ? error.message : String(error);
  } finally {
    clearTimeout(timeoutId);
  }
}

async function extractGitHubError(response: Response): Promise<string> {
  try {
    const data = (await response.json()) as { message?: unknown };
    if (typeof data.message === "string" && data.message.trim()) {
      return `GitHub API HTTP ${response.status}: ${data.message.trim()}`;
    }
  } catch {
    // Ignore non-JSON error bodies and fall back to status code.
  }
  return `GitHub API HTTP ${response.status}`;
}

async function resolveGitHubToken(): Promise<string | null> {
  const envToken =
    process.env.INFIMIUM_GITHUB_TOKEN?.trim() ||
    process.env.GITHUB_TOKEN?.trim() ||
    process.env.GH_TOKEN?.trim();

  if (envToken) {
    return envToken;
  }

  if (process.env.INFIMIUM_ISSUE_USE_GH_CLI?.trim() === "false") {
    return null;
  }

  try {
    const { stdout } = await execFileAsync("gh", ["auth", "token"], {
      timeout: GH_CLI_TIMEOUT_MS
    });
    const cliToken = stdout.trim();
    return cliToken || null;
  } catch {
    return null;
  }
}

export function resolveRepository(explicitRepository?: string): string {
  const candidate =
    explicitRepository?.trim() ||
    process.env.INFIMIUM_ISSUE_REPO?.trim() ||
    DEFAULT_ISSUE_REPOSITORY;

  if (!REPOSITORY_PATTERN.test(candidate)) {
    throw new Error(
      `Invalid GitHub repository "${candidate}". Expected format "owner/repo".`
    );
  }

  return candidate;
}

export function buildLabels(
  category: InfimiumIssueCategory,
  customLabels?: string[]
): string[] {
  const labels = new Set<string>();
  const defaultLabel = CATEGORY_LABEL_MAP[category];
  if (defaultLabel) {
    labels.add(defaultLabel);
  }

  for (const label of customLabels ?? []) {
    const trimmed = label.trim();
    if (trimmed) {
      labels.add(trimmed);
    }
  }

  return [...labels].slice(0, 10);
}

export function deriveTitleFromDescription(description: string): string {
  const firstLine =
    description
      .split(/\r?\n/)
      .map((line) => line.trim())
      .find(Boolean) ?? "Infimium issue";

  const cleaned = firstLine.replace(/^#+\s*/, "").trim();
  if (cleaned.length <= 80) {
    return cleaned;
  }

  const sliced = cleaned.slice(0, 77);
  const lastSpace = sliced.lastIndexOf(" ");
  return `${lastSpace > 40 ? sliced.slice(0, lastSpace) : sliced}...`;
}

export function formatIssueMarkdownBody(input: {
  category: InfimiumIssueCategory;
  severity: InfimiumIssueSeverity | null;
  description: string;
  stepsToReproduce?: string;
  expectedBehavior?: string;
  actualBehavior?: string;
  diagnostics: IssueDiagnostics | null;
}): string {
  const sections: string[] = [
    `**Type:** ${CATEGORY_TITLE_MAP[input.category]}${input.severity ? ` | **Severity:** ${input.severity}` : ""}`,
    `### Description\n\n${input.description}`
  ];

  if (input.stepsToReproduce) {
    sections.push(`### Steps to Reproduce\n\n${input.stepsToReproduce}`);
  }

  if (input.expectedBehavior) {
    sections.push(`### Expected Behavior\n\n${input.expectedBehavior}`);
  }

  if (input.actualBehavior) {
    sections.push(`### Actual Behavior\n\n${input.actualBehavior}`);
  }

  if (input.diagnostics) {
    sections.push(
      [
        "### Environment",
        `- **Infimium:** ${input.diagnostics.infimiumVersion}`,
        `- **Node.js:** ${input.diagnostics.nodeVersion}`,
        `- **OS:** ${input.diagnostics.platform} (${input.diagnostics.arch})`
      ].join("\n")
    );
  }

  sections.push("---\n*Raised via `infimium_issue` MCP tool.*");
  return sections.join("\n\n");
}

export function buildNewIssueUrl(
  repository: string,
  title: string,
  body: string,
  labels: string[]
): string {
  const baseUrl = `https://github.com/${repository}/issues/new`;
  const buildWithBody = (candidateBody: string): string => {
    const params = new URLSearchParams();
    params.set("title", title);
    params.set("body", candidateBody);
    if (labels.length > 0) {
      params.set("labels", labels.join(","));
    }
    return `${baseUrl}?${params.toString()}`;
  };

  const fullUrl = buildWithBody(body);
  if (fullUrl.length <= MAX_NEW_ISSUE_URL_LENGTH) {
    return fullUrl;
  }

  const truncationNotice = "\n\n_(Truncated for URL length; full details are saved locally.)_";
  let low = 0;
  let high = body.length;
  while (low < high) {
    const mid = Math.ceil((low + high) / 2);
    const candidate = buildWithBody(`${body.slice(0, mid)}${truncationNotice}`);
    if (candidate.length <= MAX_NEW_ISSUE_URL_LENGTH) {
      low = mid;
    } else {
      high = mid - 1;
    }
  }

  return buildWithBody(`${body.slice(0, low)}${truncationNotice}`);
}

async function persistLocalIssue(
  issuesDir: string,
  record: InfimiumIssueRecord
): Promise<{ localRecordPath: string | null; localSaveError: string | null }> {
  const timestamp = record.createdAt.replace(/[:.]/g, "-");
  const slug = slugify(record.title);
  const filePath = resolve(issuesDir, `${timestamp}-${record.id.slice(0, 8)}-${slug}.json`);

  try {
    await mkdir(issuesDir, { recursive: true });
    await writeFile(filePath, `${JSON.stringify(record, null, 2)}\n`, "utf8");
    return { localRecordPath: filePath, localSaveError: null };
  } catch (error: unknown) {
    return {
      localRecordPath: null,
      localSaveError: error instanceof Error ? error.message : String(error)
    };
  }
}

async function listLocalIssues(
  issuesDir: string,
  limit: number
): Promise<InfimiumIssueRecord[]> {
  if (!existsSync(issuesDir)) {
    return [];
  }

  const entries = await readdir(issuesDir, { withFileTypes: true });
  const records: InfimiumIssueRecord[] = [];

  for (const entry of entries) {
    if (!entry.isFile() || !entry.name.endsWith(".json")) {
      continue;
    }

    try {
      const content = await readFile(resolve(issuesDir, entry.name), "utf8");
      const parsed = JSON.parse(content) as Partial<InfimiumIssueRecord>;
      if (parsed && typeof parsed.id === "string" && typeof parsed.title === "string") {
        records.push(parsed as InfimiumIssueRecord);
      }
    } catch {
      // Skip malformed local issue files rather than failing the listing.
    }
  }

  records.sort((a, b) => (b.createdAt ?? "").localeCompare(a.createdAt ?? ""));
  return records.slice(0, limit);
}

function collectSafeDiagnostics(readVersion: () => string): IssueDiagnostics {
  return {
    infimiumVersion: readVersion(),
    nodeVersion: process.version,
    platform: process.platform,
    arch: process.arch
  };
}

function readPackageVersion(): string {
  const currentDir = dirname(fileURLToPath(import.meta.url));
  for (const relativePath of ["../../package.json", "../../../package.json"]) {
    const candidate = resolve(currentDir, relativePath);
    if (!existsSync(candidate)) {
      continue;
    }

    try {
      const parsed = JSON.parse(readFileSync(candidate, "utf8")) as { version?: unknown };
      if (typeof parsed.version === "string" && parsed.version.trim()) {
        return parsed.version.trim();
      }
    } catch {
      return "unknown";
    }
  }

  return "unknown";
}

function slugify(value: string): string {
  const normalized = value
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");

  return (normalized || "issue").slice(0, 48);
}

function clampLimit(limit: number): number {
  if (!Number.isFinite(limit)) {
    return 10;
  }
  return Math.max(1, Math.min(50, Math.trunc(limit)));
}
