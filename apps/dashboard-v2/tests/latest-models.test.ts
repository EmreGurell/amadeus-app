import { splitLatestModels, formatModelName } from "@/lib/latest-models";

const m = (...ids: string[]) => ids.map((id) => ({ id }));
const ids = (list: { id: string }[]) => list.map((model) => model.id);

describe("splitLatestModels", () => {
  it("takes the newest model of each claude family, newest version first", () => {
    const { latest, rest } = splitLatestModels(m("default", "claude-sonnet-5-5", "claude-opus-5-5", "claude-opus-5", "claude-haiku-5-5", "claude-opus-4-1"));
    expect(ids(latest)).toEqual(["claude-sonnet-5-5", "claude-opus-5-5", "claude-haiku-5-5"]);
    expect(ids(rest)).toEqual(["default", "claude-opus-5", "claude-opus-4-1"]);
  });

  it("orders gpt-6, gpt-6.3 and gpt-6.10 numerically, per family", () => {
    const { latest, rest } = splitLatestModels(m("gpt-6", "gpt-6.3", "gpt-6.10", "gpt-6.3-astra", "gpt-6-sol", "gpt-6.2-sol"));
    expect(ids(latest)).toEqual(["gpt-6.10", "gpt-6.3-astra", "gpt-6.2-sol"]);
    expect(ids(rest)).toEqual(["gpt-6", "gpt-6.3", "gpt-6-sol"]);
  });

  it("never lets a dated id beat the undated id of the same version", () => {
    const first = splitLatestModels(m("claude-opus-5-20260101", "claude-opus-5"));
    expect(ids(first.latest)).toEqual(["claude-opus-5"]);
    expect(ids(first.rest)).toEqual(["claude-opus-5-20260101"]);
    const dated = splitLatestModels(m("claude-sonnet-5-20260101", "claude-sonnet-5-20260301"));
    expect(ids(dated.latest)).toEqual(["claude-sonnet-5-20260301"]);
    const newer = splitLatestModels(m("claude-opus-5", "claude-opus-5-1-20260101"));
    expect(ids(newer.latest)).toEqual(["claude-opus-5-1-20260101"]);
  });

  it("keeps catalog order on equal versions", () => {
    const { latest } = splitLatestModels(m("claude-sonnet-5", "claude-opus-5", "claude-fable-5"));
    expect(ids(latest)).toEqual(["claude-sonnet-5", "claude-opus-5", "claude-fable-5"]);
  });

  it("sends default and unparsable ids to rest", () => {
    const { latest, rest } = splitLatestModels(m("default", "o3-mini", "claude-3-5-sonnet-20241022", "gpt-4o", "claude-opus-5"));
    expect(ids(latest)).toEqual(["claude-opus-5"]);
    expect(ids(rest)).toEqual(["default", "o3-mini", "claude-3-5-sonnet-20241022", "gpt-4o"]);
  });

  it("sends a family that only has old versions to rest", () => {
    const { latest, rest } = splitLatestModels(m("claude-opus-5", "claude-haiku-4-5", "gpt-6", "gpt-5", "gpt-5-terra"));
    expect(ids(latest)).toEqual(["gpt-6", "claude-opus-5"]);
    expect(ids(rest)).toEqual(["claude-haiku-4-5", "gpt-5", "gpt-5-terra"]);
  });

  it("judges old-only per brand and loses nothing", () => {
    const input = m("gpt-6", "claude-opus-4", "default", "gpt-6-terra", "x");
    const { latest, rest } = splitLatestModels(input);
    expect(ids(latest)).toEqual(["gpt-6", "gpt-6-terra", "claude-opus-4"]);
    expect([...ids(latest), ...ids(rest)].sort()).toEqual(ids(input).sort());
  });

  it("handles an empty list", () => {
    expect(splitLatestModels([])).toEqual({ latest: [], rest: [] });
  });
});

describe("formatModelName", () => {
  it("reads ids, CLI aliases and unknown names", () => {
    expect(formatModelName("claude-opus-5-5")).toBe("Opus 5.5");
    expect(formatModelName("gpt-6.3-astra")).toBe("GPT-6.3 Astra");
    expect(formatModelName("opus")).toBe("Opus (en güncel)");
    expect(formatModelName("qwen3:14b")).toBe("qwen3:14b");
  });
});
