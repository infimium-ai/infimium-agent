import { loadConfig } from "../config.js";
import {
  runDepGraph,
  type DepGraphFormat,
  type DepGraphScope
} from "../tools/dep-graph.js";

export async function runDepGraphCommand(args: string[] = process.argv.slice(3)): Promise<void> {
  let format: DepGraphFormat = "detailed";
  let scope: DepGraphScope | undefined;
  let maxItems: number | undefined;
  const parts: string[] = [];

  for (let index = 0; index < args.length; index += 1) {
    const arg = args[index];
    if (arg === "--compact") {
      format = "compact";
      continue;
    }
    if (arg === "--project") {
      scope = "project";
      format = "compact";
      continue;
    }
    if (arg === "--max") {
      const value = args[index + 1];
      const parsed = Number(value);
      if (!value || !Number.isInteger(parsed) || parsed <= 0) {
        throw new Error("--max requires a positive integer");
      }
      maxItems = parsed;
      index += 1;
      continue;
    }
    parts.push(arg);
  }

  const symbolName = parts.join(" ").trim();
  if (!symbolName && scope !== "project") {
    throw new Error('Missing symbol name. Usage: infimium dep-graph "runDoctorCommand" [--compact] or infimium dep-graph --project');
  }

  const config = loadConfig({ requireSearchApiKey: false });
  console.log(
    runDepGraph(symbolName || "*", {
      codebasePath: config.codebasePath ?? process.cwd(),
      format,
      scope,
      maxItems
    })
  );
}
