import { afterEach, describe, expect, it, vi } from "vitest";

import { runFetchUrl } from "../src/tools/fetch-url.js";

function htmlResponse(html: string, status = 200): Response {
  return {
    headers: new Headers({ "content-type": "text/html; charset=utf-8" }),
    status,
    text: async () => html
  } as Response;
}

describe("FetchUrlTool", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("returns markdown from a simple HTML page", async () => {
    const fetchMock = vi.fn<typeof fetch>();
    fetchMock.mockResolvedValue(
      htmlResponse(
        "<html><body><nav>Menu</nav><main><h1>Hello</h1><p>World</p></main></body></html>"
      )
    );
    vi.stubGlobal("fetch", fetchMock);

    const output = await runFetchUrl("https://example.com");

    expect(output).toBe("Hello\n=====\n\nWorld");
  });

  it("returns an HTTP error for non-200 responses", async () => {
    const fetchMock = vi.fn<typeof fetch>();
    fetchMock.mockResolvedValue(htmlResponse("Not found", 404));
    vi.stubGlobal("fetch", fetchMock);

    const output = await runFetchUrl("https://example.com/missing");

    expect(output).toBe("Failed to fetch https://example.com/missing: HTTP 404");
  });

  it("releases the response body when the request is rejected", async () => {
    const cancel = vi.fn().mockResolvedValue(undefined);
    const fetchMock = vi.fn<typeof fetch>();
    fetchMock.mockResolvedValue({
      headers: new Headers({ "content-type": "text/html" }),
      status: 500,
      body: { cancel }
    } as unknown as Response);
    vi.stubGlobal("fetch", fetchMock);

    const output = await runFetchUrl("https://example.com/error");

    expect(output).toBe("Failed to fetch https://example.com/error: HTTP 500");
    expect(cancel).toHaveBeenCalledTimes(1);
  });

  it("returns a timeout message when the request aborts", async () => {
    const fetchMock = vi.fn<typeof fetch>();
    fetchMock.mockRejectedValue(new DOMException("The operation was aborted", "AbortError"));
    vi.stubGlobal("fetch", fetchMock);

    const output = await runFetchUrl("https://example.com/slow");

    expect(output).toBe("Timeout fetching https://example.com/slow");
  });

  it("rejects pages whose declared size exceeds the download cap", async () => {
    const cancel = vi.fn().mockResolvedValue(undefined);
    const fetchMock = vi.fn<typeof fetch>();
    fetchMock.mockResolvedValue({
      headers: new Headers({
        "content-type": "text/html",
        "content-length": String(6 * 1024 * 1024)
      }),
      status: 200,
      body: { cancel },
      text: async () => {
        throw new Error("body should not be read");
      }
    } as unknown as Response);
    vi.stubGlobal("fetch", fetchMock);

    const output = await runFetchUrl("https://example.com/huge");

    expect(output).toBe("Failed to fetch https://example.com/huge: response body exceeds 5 MB");
    expect(cancel).toHaveBeenCalledTimes(1);
  });

  it("stops streaming a body that grows past the download cap", async () => {
    const chunk = new Uint8Array(1024 * 1024).fill(120);
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        for (let index = 0; index < 6; index += 1) {
          controller.enqueue(chunk);
        }
        controller.close();
      }
    });
    const fetchMock = vi.fn<typeof fetch>();
    fetchMock.mockResolvedValue({
      headers: new Headers({ "content-type": "text/html" }),
      status: 200,
      body
    } as unknown as Response);
    vi.stubGlobal("fetch", fetchMock);

    const output = await runFetchUrl("https://example.com/stream");

    expect(output).toBe("Failed to fetch https://example.com/stream: response body exceeds 5 MB");
  });

  it("rejects non-HTTP URL schemes without making a request", async () => {
    const fetchMock = vi.fn<typeof fetch>();
    vi.stubGlobal("fetch", fetchMock);

    const output = await runFetchUrl("file:///etc/passwd");

    expect(output).toContain("Only http and https URLs are supported");
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
