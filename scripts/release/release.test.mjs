import assert from "node:assert/strict";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { manifest } from "./latest.mjs";
import { compare, parseTag } from "./version.mjs";

test("a tag says its version and its channel", () => {
  assert.equal(parseTag("v1.2.3").beta, false);
  assert.deepEqual([parseTag("v1.2.3-beta.4").version, parseTag("v1.2.3-beta.4").beta], ["1.2.3-beta.4", true]);
  for (const tag of ["1.2.3", "v1.2", "v01.2.3", "v1.2.3-rc.1", "v1.2.3-beta.0", "v1.2.3-beta", "v1.2.3; echo x"]) assert.throws(() => parseTag(tag), tag);
});

test("a beta comes before its stable version and after the one before it", () => {
  const order = ["1.2.9", "1.3.0-beta.2", "1.3.0-beta.10", "1.3.0", "1.10.0-beta.1"];
  for (let i = 1; i < order.length; i++) {
    assert.equal(compare(order[i], order[i - 1]), 1);
    assert.equal(compare(order[i - 1], order[i]), -1);
  }
  assert.equal(compare("1.3.0", "1.3.0"), 0);
});

test("every platform has its package and its signature, or nothing is published", () => {
  const dir = mkdtempSync(join(tmpdir(), "amadeus-release-"));
  try {
    const names = ["Amadeus_1.2.3_aarch64.app.tar.gz", "Amadeus_1.2.3_x64.app.tar.gz", "Amadeus_1.2.3_x64-setup.exe"];
    for (const name of names) { writeFileSync(join(dir, name), "x"); writeFileSync(join(dir, `${name}.sig`), `sig-${name}\n`); }
    const made = manifest("someone/amadeus", "v1.2.3", dir, "\nNotlar\n");
    assert.equal(made.version, "1.2.3");
    assert.equal(made.notes, "Notlar");
    assert.equal(made.platforms["windows-x86_64"].signature, `sig-${names[2]}`);
    assert.equal(made.platforms["darwin-aarch64"].url, `https://github.com/someone/amadeus/releases/download/v1.2.3/${names[0]}`);
    rmSync(join(dir, `${names[1]}.sig`));
    assert.throws(() => manifest("someone/amadeus", "v1.2.3", dir, ""));
    rmSync(join(dir, names[1]));
    assert.throws(() => manifest("someone/amadeus", "v1.2.3", dir, ""), /darwin-x86_64/);
  } finally { rmSync(dir, { recursive: true }); }
});
