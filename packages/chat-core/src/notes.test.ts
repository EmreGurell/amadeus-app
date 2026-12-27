import assert from "node:assert/strict";
import test from "node:test";
import { noteFolder, noteMarkdown, noteTitle } from "./notes.ts";

test("a note is shown without its property block and with its links as links", () => {
  assert.equal(noteMarkdown("---\na: 1\n---\n[[A b#c|d]] `[[x]]`"), "[d](#not/A%20b) `[[x]]`");
  assert.equal(noteTitle("Ev/Bahçe.md"), "Bahçe");
  assert.equal(noteFolder("Ev/İç/Bahçe.md"), "Ev/İç");
  assert.equal(noteFolder("a.md"), "");
});
