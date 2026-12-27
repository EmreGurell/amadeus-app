import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  automationTaskErrorLabel,
  classifyAutomationRun,
} from "../src/components/app/automations/automation-run-stats.ts";
import { automationRunDotTone, runOutcomeLabel } from "../src/components/app/automations/automation-format.ts";

const classificationFixtures = JSON.parse(readFileSync(
  new URL("./fixtures/automation-run-classifications.json", import.meta.url),
  "utf8",
));
const REVIEW_PENDING = "verification_pending: Sonuç bağımsız inceleme bekliyor";
const VERIFICATION_ACCEPTED = "verification_accepted:";
const VERIFICATION_REJECTED = "verification_rejected:";

test("matches the shared automation run classification fixtures", () => {
  for (const fixture of classificationFixtures) {
    assert.equal(classifyAutomationRun(fixture.run), fixture.expected, fixture.name);
    if (fixture.expected_label) assert.equal(runOutcomeLabel(fixture.run), fixture.expected_label, fixture.name);
    if (fixture.expected_dot_tone) assert.equal(automationRunDotTone(fixture.run), fixture.expected_dot_tone, fixture.name);
  }
});

test("automation success requires a completed task and errors include failed delivery", () => {
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", detail: null }), "success");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "running", detail: null }), "neutral");
  assert.equal(classifyAutomationRun({ outcome: "skipped", task_status: null, detail: null }), "neutral");
  assert.equal(classifyAutomationRun({ outcome: "error", task_status: null, detail: null }), "failure");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", task_error: "delivery failed", detail: null }), "success");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", detail: { delivery: [{ status: "failed" }] } }), "failure");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", detail: { delivery: [{ status: "blocked_adapter_unavailable" }] } }), "failure");
  const deliveryPending = { type: "connector", status: "pending_result" };
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", detail: { delivery: [{ type: "connector", status: "sent" }] } }), "success");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", detail: { delivery: [deliveryPending] } }), "pending");
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "done", detail: { delivery: [deliveryPending] } }), "Teslim bekleniyor");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", detail: { delivery: [{ type: "connector", status: "ready_unposted" }] } }), "neutral");
});

test("task state classifies review marks and the work history translates them", () => {
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "paused", task_error: REVIEW_PENDING, detail: null }), "neutral");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "done", task_error: `${VERIFICATION_ACCEPTED} testler geçti`, detail: null }), "success");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "error", task_error: `${VERIFICATION_REJECTED} kanıt yetersiz`, detail: null }), "failure");
  assert.equal(automationTaskErrorLabel(REVIEW_PENDING), "İnceleme bekliyor");
  assert.equal(automationTaskErrorLabel(`${VERIFICATION_ACCEPTED} testler geçti`), "İncelendi, kabul edildi");
  assert.equal(automationTaskErrorLabel(`${VERIFICATION_REJECTED} kanıt yetersiz`), "İncelendi, reddedildi");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "error", task_error: "cancelled: Kullanıcı tarafından çalıştırılmadan iptal edildi", detail: null }), "neutral");
  assert.equal(automationTaskErrorLabel("cancelled: Kullanıcı tarafından çalıştırılmadan iptal edildi"), "İptal edildi");
});

test("preview, list and work history share the same task status labels", () => {
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "paused", task_error: REVIEW_PENDING, detail: null }), "İnceleme bekliyor");
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "paused", task_error: "paused by user", detail: null }), "Duraklatıldı");
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "paused", task_review_pending: true, classification: "neutral", detail: null }), "İnceleme bekliyor");
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "pending", detail: null }), "Çalıştırıcı bekleniyor");
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "running", detail: null }), "Görev sürüyor");
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "done", detail: { delivery: [{ type: "connector", status: "pending_result" }] } }), "Teslim bekleniyor");
  assert.equal(runOutcomeLabel({ outcome: "created", task_status: "error", task_error: "cancelled: Kullanıcı tarafından çalıştırılmadan iptal edildi", detail: null }), "İptal edildi");
});

test("only completed work counts as success; skipped and active work stay neutral", () => {
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "pending", detail: null }), "neutral");
  assert.equal(classifyAutomationRun({ outcome: "created", task_status: "running", detail: null }), "neutral");
  assert.equal(classifyAutomationRun({ outcome: "skipped", task_status: null, detail: null }), "neutral");
});
