import assert from "node:assert/strict";
import test from "node:test";
import { groupSystemMessagePresentation } from "../src/components/app/group-chat-display.ts";
import { roomParticipantMention } from "../src/components/app/group-brand-data.ts";

test("task-bearing invite system rows show the full delegated task below their label", () => {
  const task = "İlk aşama: dosyaları incele.\nSonra bulguları gruba yaz.";
  const presentation = groupSystemMessagePresentation({
    seq: 1,
    agent_id: "amadeus",
    type: "invite",
    content: task,
    mentions: ["codex"],
    created_at: "2026-10-01T00:00:00Z",
  }, [
    { id: "amadeus", name: "Amadeus" },
    { id: "codex", name: "Codex" },
  ], "Kullanıcı");

  assert.deepEqual(presentation, { text: "Amadeus → Codex’ye devretti", task, actor: "Amadeus", detail: " → Codex’ye devretti" });
});

test("invites without a task keep the regular invitation row", () => {
  const presentation = groupSystemMessagePresentation({
    seq: 2,
    agent_id: "user",
    type: "invite",
    content: "",
    mentions: ["codex"],
    created_at: "2026-10-01T00:00:00Z",
  }, [{ id: "codex", name: "Codex" }], "Ada");

  assert.deepEqual(presentation, { text: "Ada, Codex'ı davet etti.", actor: "Ada", detail: ", Codex'ı davet etti." });
});

test("brand participants use friendly names and explicit mentions when an agent ID collides", () => {
  const presentation = groupSystemMessagePresentation({
    seq: 3,
    agent_id: "brand:claude",
    type: "invite",
    content: "",
    mentions: ["brand:codex"],
    created_at: "2026-10-01T00:00:00Z",
  }, [{ id: "claude", name: "Claude specialist" }], "Ada");

  assert.deepEqual(presentation, {
    text: "Claude, Codex'ı davet etti.",
    actor: "Claude",
    detail: ", Codex'ı davet etti.",
  });
  assert.equal(roomParticipantMention("brand:claude"), "@claude");
  assert.equal(roomParticipantMention("brand:claude", true), "@brand:claude");
});
