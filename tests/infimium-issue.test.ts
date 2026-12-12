import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { parse as parseYaml } from "yaml";

import { parseInfimiumIssueCliArgs } from "../src/commands/infimium-issue.js";
import {
  buildLabels,
  buildNewIssueUrl,
  deriveTitleFromDescription,
  runInfimiumIssueTool,
  type InfimiumIssueRecord
} from "../src/tools/infimium-issue.js";

function createTempIssuesDir(): string {
  const baseTmp = process.platform === "darwin" ? "/private/tmp" : tmpdir();
  return mkdtempSync(join(baseTmp, "infimium-issue-test-"));
}

describe("infimium_issue tool", () => {
  const tempDirs: string[] = [];

  afterEach(() => {
    for (const dir of tempDirs.splice(0)) {
      try {
        chmodSync(dir, 0o755);
      } catch {
        // Ignore cleanup permission reset errors if directory was not created.
      }
      rmSync(dir, { recursive: true, force: true });
    }
    vi.restoreAllMocks();
  });

  it("stages a dry-run issue locally with safe diagnostics and a prefilled URL", async () => {
    const issuesDir = createTempIssuesDir();
    tempDirs.push(issuesDir);
    const fetchMock = vi.fn<typeof fetch>();

    const raw = await runInfimiumIssueTool(
      {
        title: "Add support for Ruby AST parsing",
        description: "Support method extraction in .rb files.",
        category: "feature",
        severity: "medium",
        expected_behavior: "Ruby methods appear in semantic_code_search.",
        labels: ["indexer", "enhancement"],
        dry_run: true
      },
      {
        issuesDir,
        fetchImpl: fetchMock,
        readVersion: () => "0.5.12"
      }
    );

    expect(fetchMock).not.toHaveBeenCalled();
    const parsed = parseYaml(raw) as Record<string, unknown>;
    expect(parsed.status).toBe("dry_run");
    expect(parsed.category).toBe("feature");
    expect(parsed.severity).toBe("medium");
    expect(parsed.labels).toEqual(["enhancement", "indexer"]);
    expect(parsed.repository).toBe("infimium-ai/infimium-agent");
    expect(String(parsed.newIssueUrl)).toContain(
      "https://github.com/infimium-ai/infimium-agent/issues/new?"
    );

    const savedPath = String(parsed.localRecordPath);
    const savedRecord = JSON.parse(readFileSync(savedPath, "utf8")) as InfimiumIssueRecord;
    expect(savedRecord.markdownBody).toContain("**Infimium:** 0.5.12");
    expect(savedRecord.markdownBody).toContain("Ruby methods appear in semantic_code_search.");
  });

  it("submits directly to GitHub REST API when an auth token is available", async () => {
    const issuesDir = createTempIssuesDir();
    tempDirs.push(issuesDir);
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValue({
      ok: true,
      status: 201,
      json: async () => ({
        number: 99,
        html_url: "https://github.com/infimium-ai/infimium-agent/issues/99"
      })
    } as Response);

    const raw = await runInfimiumIssueTool(
      {
        title: "Doctor check fails silently on custom port",
        description: "Running infimium doctor ignores custom OLLAMA_HOST port.",
        category: "bug",
        steps_to_reproduce: "1. Set OLLAMA_HOST\n2. Run infimium doctor",
        actual_behavior: "Checks localhost:11434 instead."
      },
      {
        issuesDir,
        fetchImpl: fetchMock,
        resolveToken: async () => "test-gh-token",
        readVersion: () => "0.5.12"
      }
    );

    expect(fetchMock).toHaveBeenCalledOnce();
    const [url, init] = fetchMock.mock.calls[0] ?? [];
    expect(url).toBe("https://api.github.com/repos/infimium-ai/infimium-agent/issues");
    expect((init?.headers as Record<string, string>)?.Authorization).toBe("Bearer test-gh-token");

    const parsed = parseYaml(raw) as Record<string, unknown>;
    expect(parsed.status).toBe("created");
    expect(parsed.issueNumber).toBe(99);
    expect(parsed.issueUrl).toBe("https://github.com/infimium-ai/infimium-agent/issues/99");
  });

  it("falls back cleanly to staged_local when GitHub API returns an error", async () => {
    const issuesDir = createTempIssuesDir();
    tempDirs.push(issuesDir);
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValue({
      ok: false,
      status: 403,
      json: async () => ({ message: "Resource not accessible by integration" })
    } as Response);

    const raw = await runInfimiumIssueTool(
      {
        description: "Allow filtering dep_graph by directory prefix.",
        category: "enhancement",
        include_diagnostics: false
      },
      {
        issuesDir,
        fetchImpl: fetchMock,
        resolveToken: async () => "expired-token"
      }
    );

    const parsed = parseYaml(raw) as Record<string, unknown>;
    expect(parsed.status).toBe("staged_local");
    expect(parsed.title).toBe("Allow filtering dep_graph by directory prefix.");
    expect(String(parsed.submissionError)).toContain("403");
    expect(String(parsed.newIssueUrl)).toContain("issues/new?");

    const savedRecord = JSON.parse(
      readFileSync(String(parsed.localRecordPath), "utf8")
    ) as InfimiumIssueRecord;
    expect(savedRecord.diagnostics).toBeNull();
  });

  it("stages locally without failing when no token exists and lists saved issues", async () => {
    const issuesDir = createTempIssuesDir();
    tempDirs.push(issuesDir);

    await runInfimiumIssueTool(
      {
        title: "First question",
        description: "How does multi-root workspace indexing prioritize gitignored files?",
        category: "question"
      },
      {
        issuesDir,
        resolveToken: async () => null
      }
    );

    await runInfimiumIssueTool(
      {
        title: "Second docs item",
        description: "Document INFIMIUM_ISSUE_REPO environment variable.",
        category: "docs"
      },
      {
        issuesDir,
        resolveToken: async () => null
      }
    );

    const listYaml = await runInfimiumIssueTool(
      { action: "list", limit: 5 },
      { issuesDir }
    );
    const listed = parseYaml(listYaml) as {
      totalReturned: number;
      issues: Array<{ title: string; status: string }>;
    };
    expect(listed.totalReturned).toBe(2);
    expect(listed.issues.every((item) => item.status === "staged_local")).toBe(true);
    expect(listed.issues.map((item) => item.title).sort()).toEqual([
      "First question",
      "Second docs item"
    ]);
  });

  it("validates repository format and missing issue content", async () => {
    const issuesDir = createTempIssuesDir();
    tempDirs.push(issuesDir);

    await expect(
      runInfimiumIssueTool({ description: "" }, { issuesDir })
    ).rejects.toThrow("Provide a description");

    await expect(
      runInfimiumIssueTool(
        {
          title: "Bad repo test",
          description: "Reject malformed repository names.",
          repository: "https://evil.example.com/repo"
        },
        { issuesDir }
      )
    ).rejects.toThrow('Invalid GitHub repository');
  });

  it("still returns staged URL if local issue directory is read-only", async () => {
    const baseDir = createTempIssuesDir();
    tempDirs.push(baseDir);
    // POSIX permission bits do not make a directory unwritable on Windows, so
    // block the path with a regular file instead: mkdir() then fails
    // deterministically (ENOTDIR) on every platform.
    const blocker = join(baseDir, "not-a-directory");
    writeFileSync(blocker, "blocked", "utf8");
    const issuesDir = join(blocker, "issues");

    const raw = await runInfimiumIssueTool(
      {
        title: "Read-only fallback test",
        description: "Ensure sandboxed environments still receive prefilled URL.",
        dry_run: true
      },
      { issuesDir }
    );

    const parsed = parseYaml(raw) as Record<string, unknown>;
    expect(parsed.status).toBe("dry_run");
    expect(parsed.localRecordPath).toBeNull();
    expect(typeof parsed.localSaveError).toBe("string");
    expect(String(parsed.newIssueUrl)).toContain("issues/new?");
  });

  it("builds bounded GitHub new-issue URLs, derives titles, and maps labels cleanly", () => {
    expect(buildLabels("other")).toEqual([]);
    expect(buildLabels("docs", ["documentation", "cli"])).toEqual(["documentation", "cli"]);
    expect(deriveTitleFromDescription("# Long heading\nSecond line")).toBe("Long heading");

    const hugeBody = "x".repeat(20_000);
    const url = buildNewIssueUrl(
      "infimium-ai/infimium-agent",
      "Huge payload",
      hugeBody,
      ["bug"]
    );
    expect(url.length).toBeLessThanOrEqual(7_500);
    expect(new URL(url).searchParams.get("body")).toContain("Truncated for URL length");
  });

  it("parses CLI flags and positional descriptions", () => {
    expect(
      parseInfimiumIssueCliArgs([
        "create",
        "--title",
        "CLI Title",
        "--description",
        "CLI description",
        "--category",
        "feature",
        "--severity",
        "high",
        "--label",
        "cli",
        "--no-diagnostics",
        "--dry-run"
      ])
    ).toEqual({
      action: "create",
      title: "CLI Title",
      description: "CLI description",
      category: "feature",
      severity: "high",
      labels: ["cli"],
      include_diagnostics: false,
      dry_run: true
    });

    expect(parseInfimiumIssueCliArgs(["Index", "crashes", "on", "empty", "repo"])).toEqual({
      description: "Index crashes on empty repo"
    });

    expect(parseInfimiumIssueCliArgs(["list", "--limit", "3"])).toEqual({
      action: "list",
      limit: 3
    });
  });
});
