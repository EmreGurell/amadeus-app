import { cleanVersion, formatVersionLabel, resolveAppVersion, versionTooltip, readBuildInfo } from "@/lib/app-version";

describe("app version", () => {
  it("normalizes and rejects versions", () => {
    expect(formatVersionLabel("0.1.0")).toBe("v0.1.0");
    expect(formatVersionLabel("v1.2.3-beta.1")).toBe("v1.2.3-beta.1");
    expect(cleanVersion("not a version")).toBe("");
    expect(cleanVersion(undefined)).toBe("");
    expect(formatVersionLabel("")).toBe("");
  });
  it("prefers native, falls back on failure or garbage", async () => {
    expect(await resolveAppVersion(async () => "0.2.0", "0.1.0")).toBe("0.2.0");
    expect(await resolveAppVersion(async () => { throw new Error("x"); }, "0.1.0")).toBe("0.1.0");
    expect(await resolveAppVersion(async () => "??", "0.1.0")).toBe("0.1.0");
    expect(await resolveAppVersion(null, "v0.1.0")).toBe("0.1.0");
  });
  it("builds a tooltip with only available fields", () => {
    expect(versionTooltip("0.1.0", { version: "0.1.0", commit: "abc1234", date: "2026-10-27", mode: "üretim" }))
      .toBe("Amadeus v0.1.0\nDerleme: abc1234\nDerleme tarihi: 2026-10-27\nOrtam: üretim");
    expect(versionTooltip("0.1.0", { version: "0.1.0", commit: "", date: "", mode: "" })).toBe("Amadeus v0.1.0");
  });
  it("tolerates a missing build define", () => {
    expect(readBuildInfo()).toEqual({ version: "", commit: "", date: "", mode: "" });
  });
});
