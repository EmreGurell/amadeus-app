import assert from "node:assert/strict";
import test from "node:test";
import { approvalPartRows, approvalSummaryWithoutParts, parseApprovalParts, visibleText } from "./approval-parts.ts";
import { emptyTranscript, transcriptReducer, type StreamEvent, type TranscriptItem } from "./transcript.ts";

const cardOf = (event: Partial<StreamEvent>): TranscriptItem => transcriptReducer(emptyTranscript, {
  type: "event", id: "t:1", event: { type: "approval_request", approval_id: "ap-1", tool: "Bash", ...event },
}).items[0]!;

// The gateway's own event for `ls && rm -rf x` with ls permitted (internal/httpapi approvalEvent).
const chain: Partial<StreamEvent> = {
  input: { command: "ls && rm -rf x" }, risk: "exec", signatures: ["Bash:ls", "Bash:rm"], once_only: true,
  summary: "ls && rm -rf x — ls: izinli · rm -rf x: yalnız bu sefer (silme komutu kalıcı izin almaz) · Her zaman sunulmuyor: rm -rf x: silme komutu kalıcı izin almaz",
  parts: [
    { command: "ls", status: "allowed" },
    { command: "rm -rf x", status: "once_only", reason: "silme komutu kalıcı izin almaz" },
  ],
  always_unavailable_reason: "rm -rf x: silme komutu kalıcı izin almaz",
};

test("a chain's approval keeps its parts and why always is not offered", () => {
  const card = cardOf(chain);
  assert.deepEqual(card.parts, [
    { command: "ls", status: "allowed" },
    { command: "rm -rf x", status: "once_only", reason: "silme komutu kalıcı izin almaz" },
  ]);
  assert.equal(card.alwaysUnavailableReason, "rm -rf x: silme komutu kalıcı izin almaz");
  assert.deepEqual(approvalPartRows(card), [
    { command: "ls", status: "allowed", label: "İzinli", reason: null },
    { command: "rm -rf x", status: "once_only", label: "Yalnız bu sefer", reason: "silme komutu kalıcı izin almaz" },
  ]);
});

test("a request without parts is the item it always was", () => {
  for (const parts of [undefined, null, [], {}, "ls", 3, [null, 1, "x", [], {}]]) {
    const card = cardOf({ summary: "ls", once_only: false, parts });
    assert.equal("parts" in card, false);
    assert.equal("alwaysUnavailableReason" in card, false);
    assert.deepEqual(approvalPartRows(card), []);
    assert.equal(approvalSummaryWithoutParts(card), "ls");
  }
});

test("a broken part is left out; an unknown status waits for approval", () => {
  assert.deepEqual(parseApprovalParts([
    { command: 5, status: "allowed" }, { command: "  ", status: "allowed" }, { command: "ls" }, { command: "ls", status: 1 },
    { command: "pwd", status: "granted_forever" }, { command: "id", status: "constructor" },
    { command: "npm test", status: "needs_approval", reason: 7 }, { command: "cat .env", status: "needs_approval", reason: " korumalı yol project-env " },
  ]), [
    { command: "pwd", status: "needs_approval" }, { command: "id", status: "needs_approval" },
    { command: "npm test", status: "needs_approval" }, { command: "cat .env", status: "needs_approval", reason: "korumalı yol project-env" },
  ]);
  assert.equal(approvalPartRows(cardOf({ parts: [{ command: "pwd", status: "x" }] }))[0]!.label, "Onay bekliyor");
  assert.equal("alwaysUnavailableReason" in cardOf({ ...chain, always_unavailable_reason: 4 }), false);
});

test("characters that hide or reorder text are drawn visibly, on one line", () => {
  assert.equal(visibleText("echo a‮b​⁦"), "echo a⟨U+202E⟩b⟨U+200B⟩⟨U+2066⟩");
  assert.equal(visibleText("a\r\nb\nc\td e"), "a ↵ b ↵ c d⟨U+2028⟩e");
  assert.equal(visibleText("rm x\u0007\u{E0041}ㅤ\uD800"), "rm⟨U+00A0⟩x⟨U+0007⟩⟨U+E0041⟩⟨U+3164⟩⟨U+D800⟩");
  assert.equal(visibleText("git commit -m 'düzeltme ığüşöç 😀'"), "git commit -m 'düzeltme ığüşöç 😀'");
  const row = approvalPartRows(cardOf({ parts: [{ command: "echo ‮x", status: "once_only", reason: "a‮b" }] }))[0]!;
  assert.deepEqual([row.command, row.reason], ["echo ⟨U+202E⟩x", "a⟨U+202E⟩b"]);
});

test("the summary loses only the sentence the list already says", () => {
  assert.equal(approvalSummaryWithoutParts(cardOf(chain)), "ls && rm -rf x");
  // What the gateway says besides the parts (a protected path) stays.
  const held = cardOf({
    summary: "[korumalı yol project-env: ortam dosyası okunacak] cat .env && npm test — cat .env: onay gerekiyor (korumalı yol project-env) · npm test: onay gerekiyor · Her zaman sunulmuyor: korumalı yol project-env her seferinde sorulur",
    parts: [{ command: "cat .env", status: "needs_approval", reason: "korumalı yol project-env" }, { command: "npm test", status: "needs_approval" }],
    always_unavailable_reason: "korumalı yol project-env her seferinde sorulur",
  });
  assert.equal(approvalSummaryWithoutParts(held), "[korumalı yol project-env: ortam dosyası okunacak] cat .env && npm test");
  // A part the client could not read, or a status it does not know: the whole sentence stays, so nothing is hidden.
  const broken = { ...chain, parts: [{ command: "ls", status: "allowed" }, { command: 1, status: "once_only" }] };
  assert.equal(approvalSummaryWithoutParts(cardOf(broken)), chain.summary);
  const unknown = { ...chain, parts: [{ command: "ls", status: "allowed" }, { command: "rm -rf x", status: "new" }] };
  assert.equal(approvalSummaryWithoutParts(cardOf(unknown)), chain.summary);
});
