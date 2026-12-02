import {
  INFIMIUM_ISSUE_CATEGORIES,
  INFIMIUM_ISSUE_SEVERITIES,
  runInfimiumIssueTool,
  type InfimiumIssueArgs,
  type InfimiumIssueCategory,
  type InfimiumIssueSeverity
} from "../tools/infimium-issue.js";

/**
 * CLI handler for `infimium issue` / `infimium infimium_issue`.
 */
export async function runInfimiumIssueCommand(
  args: string[] = process.argv.slice(3)
): Promise<void> {
  const input = parseInfimiumIssueCliArgs(args);
  console.log((await runInfimiumIssueTool(input)).trimEnd());
}

export function parseInfimiumIssueCliArgs(args: string[]): InfimiumIssueArgs {
  const input: InfimiumIssueArgs = {};
  const positionalDescription: string[] = [];
  let index = 0;

  if (args[0] === "create" || args[0] === "list") {
    input.action = args[0];
    index = 1;
  }

  for (; index < args.length; index += 1) {
    const arg = args[index];

    if (arg === "--dry-run") {
      input.dry_run = true;
      continue;
    }

    if (arg === "--no-diagnostics") {
      input.include_diagnostics = false;
      continue;
    }

    if (!arg.startsWith("--")) {
      positionalDescription.push(arg);
      continue;
    }

    const value = args[index + 1];
    if (!value || value.startsWith("--")) {
      throw new Error(`${arg} requires a value`);
    }
    index += 1;

    switch (arg) {
      case "--title":
        input.title = value;
        break;
      case "--description":
        input.description = value;
        break;
      case "--category":
        if (!INFIMIUM_ISSUE_CATEGORIES.includes(value as InfimiumIssueCategory)) {
          throw new Error(
            `Invalid --category "${value}". Expected one of: ${INFIMIUM_ISSUE_CATEGORIES.join(", ")}`
          );
        }
        input.category = value as InfimiumIssueCategory;
        break;
      case "--severity":
        if (!INFIMIUM_ISSUE_SEVERITIES.includes(value as InfimiumIssueSeverity)) {
          throw new Error(
            `Invalid --severity "${value}". Expected one of: ${INFIMIUM_ISSUE_SEVERITIES.join(", ")}`
          );
        }
        input.severity = value as InfimiumIssueSeverity;
        break;
      case "--steps":
        input.steps_to_reproduce = value;
        break;
      case "--expected":
        input.expected_behavior = value;
        break;
      case "--actual":
        input.actual_behavior = value;
        break;
      case "--label":
        (input.labels ??= []).push(value);
        break;
      case "--repo":
        input.repository = value;
        break;
      case "--limit": {
        const parsedLimit = Number(value);
        if (!Number.isInteger(parsedLimit) || parsedLimit <= 0) {
          throw new Error("--limit must be a positive integer");
        }
        input.limit = parsedLimit;
        break;
      }
      default:
        throw new Error(`Unknown issue argument: ${arg}`);
    }
  }

  if (!input.description && positionalDescription.length > 0) {
    input.description = positionalDescription.join(" ");
  }

  return input;
}
