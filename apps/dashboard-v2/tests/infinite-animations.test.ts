import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";

// An endless animation runs for as long as a turn does, over a transcript that can hold thousands of rows. WebKit
// recomputes the compositing of the whole page for every frame of an animation it cannot hand to the compositor, and
// once per iteration even for one it can. So an endless animation may only move `transform` / `opacity`, and one
// iteration has to last a while (several turns of a spinner in one iteration look the same).

const SRC = path.resolve(__dirname, "../src");
const MIN_ITERATION_SECONDS = 5;
const files = readdirSync(SRC, { recursive: true, encoding: "utf8" })
  .filter((file) => /\.(css|scss|tsx|ts)$/.test(file))
  .map((file) => ({ file, text: readFileSync(path.join(SRC, file), "utf8").replace(/\/\*[\s\S]*?\*\//g, "") }));

function keyframes(): Map<string, Set<string>> {
  const found = new Map<string, Set<string>>();
  for (const { text } of files) {
    for (const match of text.matchAll(/@keyframes\s+([\w-]+)\s*\{((?:[^{}]*\{[^{}]*\})*)\s*\}/g)) {
      const properties = [...match[2]!.matchAll(/\{([^{}]*)\}/g)]
        .flatMap((block) => block[1]!.split(";").map((line) => line.split(":")[0]!.trim()).filter(Boolean));
      found.set(match[1]!, new Set([...found.get(match[1]!) ?? [], ...properties]));
    }
  }
  return found;
}

function endless(): { file: string; name: string; seconds: number }[] {
  return files.flatMap(({ file, text }) =>
    // A duration computed in a component (the loader's cells) is checked where it is rendered.
    [...text.matchAll(/([\w-]+)\s+(\d*\.?\d+|\$\{[^}]*\})(ms|s)\b[^;"`\n]*\binfinite\b/g)]
      .map((match) => ({ file, name: match[1]!,
        seconds: match[2]!.startsWith("$") ? Infinity : Number(match[2]) / (match[3] === "ms" ? 1000 : 1) })));
}

describe("endless animations", () => {
  it("finds the app's endless animations", () => {
    expect(endless().map((entry) => entry.name)).toEqual(expect.arrayContaining(
      ["pixel-on", "bui-shine", "bui-shine-text", "composer-beam-spin", "composer-beam-still", "app-spin", "app-pulse"]));
  });

  it("only move transform and opacity", () => {
    const defined = keyframes();
    for (const { file, name } of endless()) {
      expect([file, name, defined.has(name)]).toEqual([file, name, true]);
      expect([file, name, [...defined.get(name)!].filter((property) => !["transform", "opacity"].includes(property))]).toEqual([file, name, []]);
    }
  });

  it("wake the page rarely", () => {
    // The blinking caret of a settled StreamText is drawn by no app screen.
    const short = endless().filter((entry) => entry.name !== "bui-caret-blink" && entry.seconds < MIN_ITERATION_SECONDS);
    expect(short).toEqual([]);
  });

  it("leave no utility on Tailwind's one- and two-second loops", () => {
    const css = files.find(({ file }) => file === "index.css")!.text;
    expect(css).toMatch(/--animate-spin:\s*app-spin/);
    expect(css).toMatch(/--animate-pulse:\s*app-pulse/);
  });

  it("do not come back through the beam library, which animates a custom property", () => {
    expect(files.filter(({ text }) => /from "border-beam"/.test(text)).map(({ file }) => file)).toEqual([]);
  });
});
