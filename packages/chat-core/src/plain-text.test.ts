import assert from "node:assert/strict";
import { test } from "node:test";
import { fileNameLine, oneLine } from "./plain-text.ts";

test("oneLine drops every format character and turns control characters and white space into one space", () => {
  assert.equal(oneLine("fatura\u{202E}gpj.exe"), "faturagpj.exe");
  assert.equal(oneLine("\u{2066}a\u{2067}b\u{2068}c\u{2069}\u{200B}d\u{FEFF}\u{AD}"), "abcd");
  assert.equal(oneLine(" a\u0000b\r\n\tc d\u0085e "), "a b c d e");
  assert.equal(oneLine("Ğüşıöç İ 🚀"), "Ğüşıöç İ 🚀");
  for (const value of [undefined, null, 5, {}, ["a"]]) assert.equal(oneLine(value), "");
});

// The characters are listed in the source, as the phone's engine may not know \p{Cf}: the list is checked here.
test("the listed format characters are Unicode's", () => {
  const missed: string[] = [];
  for (let code = 0; code <= 0x10FFFF; code += 1) {
    if (code >= 0xD800 && code <= 0xDFFF) continue;
    const character = String.fromCodePoint(code);
    const dropped = oneLine(`a${character}b`) === "ab";
    if (dropped !== /^\p{Cf}$/u.test(character)) missed.push(code.toString(16));
  }
  assert.deepEqual(missed, []);
});

test("oneLine cuts by characters, not by code units", () => {
  assert.equal(oneLine("abcdef", 4), "abc…");
  assert.equal(oneLine("abcd", 4), "abcd");
  assert.equal(oneLine("🚀🚀🚀", 2), "🚀…");
});

test("fileNameLine cuts a long name in the middle, so its end and type stay readable", () => {
  assert.equal(fileNameLine("rapor.pdf"), "rapor.pdf");
  const long = fileNameLine(`${"a".repeat(300)}-son-hali.pdf`);
  assert.equal([...long].length, 48);
  assert.match(long, /^a+…/);
  assert.ok(long.endsWith("son-hali.pdf"));
  assert.equal(fileNameLine("rapor\u{202E}fdp.sh"), "raporfdp.sh");
});

test("a name with nothing left to show is called dosya", () => {
  for (const value of ["", " \n", "\u{202E}\u{200B}", undefined, 5]) assert.equal(fileNameLine(value), "dosya");
});
