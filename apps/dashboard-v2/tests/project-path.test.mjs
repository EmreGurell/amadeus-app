import assert from "node:assert/strict";
import test from "node:test";
import { abbreviateHomePath } from "../src/lib/project-path.ts";

test("home directory paths are abbreviated for display", () => {
  assert.equal(abbreviateHomePath("/Users/ada/Documents/amadeus", "/Users/ada"), "~/Documents/amadeus");
  assert.equal(abbreviateHomePath("/Users/ada", "/Users/ada"), "~");
});

test("paths outside the home directory stay absolute", () => {
  assert.equal(abbreviateHomePath("/Volumes/work/amadeus", "/Users/ada"), "/Volumes/work/amadeus");
});

test("Windows paths are normalized and compared without case sensitivity", () => {
  assert.equal(abbreviateHomePath("C:\\Users\\Ada\\Documents\\amadeus", "c:/users/ada"), "~/Documents/amadeus");
});
