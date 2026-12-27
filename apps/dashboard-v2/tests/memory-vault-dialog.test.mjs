import assert from "node:assert/strict";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { memoryErrorMessage } from "../src/components/app/customize/memory-error.ts";
import { decideMemoryProposal } from "../src/components/app/customize/memory-vault-actions.ts";
import { MemoryProposalPreview } from "../src/components/app/customize/memory-vault-preview.ts";

test("memory proposal preview renders a vault-write note", () => {
  const markup = renderToStaticMarkup(React.createElement(MemoryProposalPreview, {
    proposal: {
      id: "proposal-1",
      kind: "vault_write",
      proposed_content: "## Not\nİçerik",
      created_at: "2026-09-28T10:00:00Z",
      target_path: "Dev Logs/note.md",
    },
  }));
  assert.match(markup, /Yeni not/);
  assert.match(markup, /Dev Logs\/note\.md/);
  assert.match(markup, /## Not/);
});

test("memory proposal preview renders task diff lines", () => {
  const markup = renderToStaticMarkup(React.createElement(MemoryProposalPreview, {
    proposal: {
      id: "proposal-2",
      kind: "vault_task_complete",
      proposed_content: "{raw task payload}",
      created_at: "2026-09-28T10:00:00Z",
      target_path: "Boards/Engineering.md",
      task: { original_line: "- [ ] Ship", completed_line: "- [x] Ship" },
    },
  }));
  assert.match(markup, /Görev satırı/);
  assert.match(markup, /- \[ \] Ship/);
  assert.match(markup, />\+<\/span>- \[x\] Ship/);
  assert.doesNotMatch(markup, /raw task payload/);
});

test("memory proposal preview does not call a failed load empty", () => {
  const markup = renderToStaticMarkup(React.createElement(MemoryProposalPreview, { loadError: true, proposal: null }));
  assert.match(markup, /Öneriler alınamadı/);
  assert.doesNotMatch(markup, /Bekleyen öneri yok/);
});

test("approve and reject send their gateway action and proposal id", async () => {
  const calls = [];
  const send = async (path, body) => { calls.push({ path, body }); return { ok: true }; };
  await decideMemoryProposal("proposal-1", true, send);
  await decideMemoryProposal("proposal-2", false, send);
  assert.deepEqual(calls, [
    { path: "/v1/memory/approve", body: { id: "proposal-1" } },
    { path: "/v1/memory/reject", body: { id: "proposal-2" } },
  ]);
});

test("memory errors prefer gateway error and message fields, then keep the raw body", () => {
  assert.equal(memoryErrorMessage(new Error('{"error":"token bu depoya yazamıyor"}')), "token bu depoya yazamıyor");
  assert.equal(memoryErrorMessage(new Error('{"message":"vault not ready"}')), "vault not ready");
  assert.equal(memoryErrorMessage(new Error('{"message":"","error":"fallback"}')), "fallback");
  assert.equal(memoryErrorMessage(new Error('{"status":"error"}')), '{"status":"error"}');
});
