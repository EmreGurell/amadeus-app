import { describe, expect, it } from "vitest";
import { normalizeUrl } from "@/components/app/project-source-link-dialog";

describe("normalizeUrl", () => {
  it("adds https to scheme-less addresses, including host:port", () => {
    expect(normalizeUrl("go.dev/doc/effective_go")).toBe("https://go.dev/doc/effective_go");
    expect(normalizeUrl("example.org:8443/docs")).toBe("https://example.org:8443/docs");
    expect(normalizeUrl("  localhost:3000  ")).toBe("https://localhost:3000");
  });

  it("keeps explicit http and https", () => {
    expect(normalizeUrl("http://example.org/a")).toBe("http://example.org/a");
    expect(normalizeUrl("HTTPS://Example.org")).toBe("HTTPS://Example.org");
  });

  it("rejects empty input and other schemes", () => {
    expect(normalizeUrl("")).toBeNull();
    expect(normalizeUrl("ftp://example.org/x")).toBeNull();
    expect(normalizeUrl("file:///etc/passwd")).toBeNull();
    expect(normalizeUrl("mailto:a@b.co")).toBeNull();
    expect(normalizeUrl("javascript:alert(1)")).toBeNull();
  });
});
