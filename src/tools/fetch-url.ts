import { load } from "cheerio";
import TurndownService from "turndown";

const FETCH_TIMEOUT_MS = 15_000;
const MAX_OUTPUT_CHARS = 40_000;
const MAX_HTML_BYTES = 5 * 1024 * 1024;

type ExtractMode = "text" | "markdown";

export class FetchUrlTool {
  private readonly turndown = new TurndownService();

  async fetchUrl(url: string, extract: ExtractMode = "markdown"): Promise<string> {
    let parsedUrl: URL;

    try {
      parsedUrl = new URL(url);
    } catch {
      return `Invalid URL: ${url}`;
    }

    if (parsedUrl.protocol !== "http:" && parsedUrl.protocol !== "https:") {
      return `Invalid URL: ${url}. Only http and https URLs are supported.`;
    }

    const controller = new AbortController();
    const timeout = setTimeout(() => {
      controller.abort();
    }, FETCH_TIMEOUT_MS);

    try {
      const response = await fetch(parsedUrl, { signal: controller.signal });

      if (response.status < 200 || response.status >= 300) {
        await discardResponseBody(response);
        return `Failed to fetch ${url}: HTTP ${response.status}`;
      }

      const contentType = response.headers.get("content-type") ?? "unknown";
      if (!contentType.toLowerCase().includes("text/html")) {
        await discardResponseBody(response);
        return `URL returned ${contentType}, not HTML: ${url}`;
      }

      const html = await readLimitedResponseText(response, MAX_HTML_BYTES);
      if (html === null) {
        return `Failed to fetch ${url}: response body exceeds ${MAX_HTML_BYTES / (1024 * 1024)} MB`;
      }
      const markdown = this.extractMainContent(html, extract);

      return truncateOutput(markdown, url);
    } catch (error: unknown) {
      if (isAbortError(error)) {
        return `Timeout fetching ${url}`;
      }

      const message = error instanceof Error ? error.message : String(error);
      return `Failed to fetch ${url}: ${message}`;
    } finally {
      clearTimeout(timeout);
    }
  }

  private extractMainContent(html: string, extract: ExtractMode): string {
    const $ = load(html);

    $("nav, header, footer, script, style, aside, .sidebar, .ads").remove();

    const content = firstMatchingHtml($, ["article", "main", ".content", "body"]);

    if (extract === "text") {
      return load(content).text().replace(/\s+/g, " " ).trim();
    }

    return this.turndown.turndown(content).trim();
  }
}

function firstMatchingHtml(
  $: ReturnType<typeof load>,
  selectors: string[]
): string {
  for (const selector of selectors) {
    const element = $(selector).first();

    if (element.length > 0) {
      return element.html() ?? element.text();
    }
  }

  return "";
}

async function readLimitedResponseText(
  response: Response,
  maxBytes: number
): Promise<string | null> {
  const contentLength = response.headers.get("content-length");
  const declaredBytes = contentLength ? Number(contentLength) : Number.NaN;
  if (Number.isFinite(declaredBytes) && declaredBytes > maxBytes) {
    await discardResponseBody(response);
    return null;
  }

  if (!response.body) {
    const text = await response.text();
    return Buffer.byteLength(text, "utf8") > maxBytes ? null : text;
  }

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let totalBytes = 0;
  let text = "";
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) {
        break;
      }

      totalBytes += value.byteLength;
      if (totalBytes > maxBytes) {
        await reader.cancel().catch(() => undefined);
        return null;
      }

      text += decoder.decode(value, { stream: true });
    }
  } finally {
    reader.releaseLock();
  }

  return text + decoder.decode();
}

async function discardResponseBody(response: Response): Promise<void> {
  if (!response.body) {
    return;
  }

  try {
    await response.body.cancel();
  } catch {
    // The body may already be closed or locked; nothing left to release.
  }
}

function truncateOutput(content: string, url: string): string {
  if (content.length <= MAX_OUTPUT_CHARS) {
    return content;
  }

  return `${content.slice(0, MAX_OUTPUT_CHARS)}\n\n[Content truncated at 40,000 chars. Full page: ${url}]`;
}

function isAbortError(error: unknown): boolean {
  return (
    error instanceof Error &&
    (error.name === "AbortError" || error.message.toLowerCase().includes("abort"))
  );
}

export async function runFetchUrl(
  url: string,
  extract: ExtractMode = "markdown"
): Promise<string> {
  const tool = new FetchUrlTool();

  return tool.fetchUrl(url, extract);
}
