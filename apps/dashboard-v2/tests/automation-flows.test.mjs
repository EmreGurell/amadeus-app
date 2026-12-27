import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { AutomationListTableBody, stopAutomationActionClickPropagation, stopAutomationActionKeyPropagation } from "../src/components/app/automations/automation-list-table.ts";
import {
  AUTOMATION_EVENT_OPTIONS,
  automationFormHasExternalUpdate,
  automationModeForForm,
  automationRunDisabledReason,
  automationSaveDisabled,
  automationServerValidationError,
  automationEventOptions,
  automationEventSourceOptions,
  automationTriggerSourceOptions,
  automationScheduleChanged,
  CONNECTOR_DELIVERY_SKILL_IDS,
  createAutomationPayload,
  deliveryTargetsForAutomation,
  discordDeliveryDisabled,
  discordDeliveryUnavailableMessage,
  emptyAutomationForm,
  formFromRule,
  normalizeAutomationTriggerSource,
  patchAutomationPayload,
  removeConnectorDestination,
  reconcileAutomationFormWithRule,
  reconcileAutomationTarget,
  selectableDeliverySkillIds,
  submitAutomationSave,
  unsupportedDeliveryTargets,
  validateAutomationForm,
} from "../src/components/app/automations/automation-form.ts";
import { subscribeToAutomationChanges } from "../src/components/app/automations/automation-change-stream.ts";
import { parseChangeStreamLine } from "../src/components/app/change-stream.ts";
import { automationTargetLabel, runDetailReason, runOriginLabel } from "../src/components/app/automations/automation-format.ts";
import { automationAgentTargetStatus } from "../src/components/app/automations/automation-target-health.ts";
import { automationRunOutputCacheKey, formatAutomationRunPreview, isAutomationTaskInProgress, requestRuleRunOutput } from "../src/components/app/automations/automation-run-output.ts";
import { shouldShowAutomationHistoryLoading } from "../src/components/app/automations/automation-history-state.ts";
import { selectIfChanged } from "../src/components/app/automations/automation-selection.ts";
import { createAutomationTriggerHistory, rememberAutomationTrigger, selectAutomationScheduleKind, selectAutomationTriggerMode } from "../src/components/app/automations/automation-trigger-state.ts";
import { automationRuleLoadState, draftAutomationRoute } from "../src/components/app/automations/automation-route.ts";
import {
  beginAutomationRequest,
  applyAutomationRuleListResponse,
  beginAutomationRuleListRequest,
  createAutomationRequestSequenceGate,
  createAutomationRuleListRequestGate,
  isCurrentAutomationRequestResponse,
  recordAutomationRuleListMutation,
  upsertAutomationRule,
} from "../src/components/app/automations/automation-list-request.ts";
import { sendAutomationRunRequest } from "../src/components/app/automations/automation-run-request.ts";

const reviewRuleFixtures = JSON.parse(readFileSync(new URL("./fixtures/automation-review-rules.json", import.meta.url), "utf8"));

test("automation history only shows loading before its first result or while appending", () => {
  assert.equal(shouldShowAutomationHistoryLoading(false, false), true);
  assert.equal(shouldShowAutomationHistoryLoading(true, false), false);
  assert.equal(shouldShowAutomationHistoryLoading(true, true), true);
});

test("reselecting automation choices is a no-op and trigger settings return within the editor session", () => {
  let selectionChanges = 0;
  selectIfChanged("schedule", "schedule", () => { selectionChanges += 1; });
  assert.equal(selectionChanges, 0);
  selectIfChanged("schedule", "event", () => { selectionChanges += 1; });
  assert.equal(selectionChanges, 1);

  const weekly = { type: "weekly", at: "10:15", days: ["mon", "wed"] };
  const history = createAutomationTriggerHistory(weekly);
  const context = { skills: [], targetKind: null, gmailStatus: "connected" };
  assert.equal(selectAutomationTriggerMode(history, weekly, "schedule", context), weekly);
  const daily = selectAutomationScheduleKind(history, weekly, "daily");
  assert.deepEqual(daily, { type: "daily", at: "10:15" });
  const restoredWeekly = selectAutomationScheduleKind(history, daily, "weekly");
  assert.deepEqual(restoredWeekly, weekly);
  assert.equal(selectAutomationScheduleKind(history, restoredWeekly, "weekly"), restoredWeekly);

  const withEvent = selectAutomationTriggerMode(history, restoredWeekly, "event", context);
  const customEvent = { ...withEvent, name: "task.failed", filters: { subject_contains: "urgent" } };
  rememberAutomationTrigger(history, customEvent);
  const restoredSchedule = selectAutomationTriggerMode(history, customEvent, "schedule", context);
  assert.deepEqual(restoredSchedule, weekly);
  const withStatus = selectAutomationTriggerMode(history, customEvent, "status", context);
  assert.equal(withStatus.type, "status");
  assert.deepEqual(selectAutomationTriggerMode(history, withStatus, "event", context), customEvent);
  assert.equal(withEvent.type, "event");
});

test("automation list renders the rule name, target, trigger and status", () => {
  const html = renderToStaticMarkup(React.createElement(AutomationListTableBody, {
    rows: [{
      id: 12,
      name: "Sabah brifingi",
      targetIcon: React.createElement("span", null, "Hera"),
      targetLabel: "Hera botu",
      targetTone: "text-warning",
      trigger: "Her gün 09:00",
      tools: React.createElement("span", null, "Open Work"),
      lastRun: "az önce",
      dotTone: "bg-success",
      enabled: true,
    }],
    onOpen: () => undefined,
  }));

  assert.match(html, /Sabah brifingi/);
  assert.match(html, /Hera botu/);
  assert.match(html, /text-warning/);
  assert.match(html, /Her gün 09:00/);
  assert.match(html, /Open Work/);
  assert.match(html, /az önce/);
});

test("legacy automation targets keep their identity and show actionable status", () => {
  assert.deepEqual(automationAgentTargetStatus(
    { kind: "agent", agentId: "orchestrator" },
    [],
  ), {
    kind: "missing",
    label: "orchestrator (bulunamadı)",
    message: "Bot bulunamadı: orchestrator — başka bir bot seç",
  });
  assert.deepEqual(automationAgentTargetStatus(
    { kind: "agent", agentId: "hera" },
    [{ id: "hera", name: "Hera", disabled: true }],
  ), {
    kind: "disabled",
    label: "Hera (devre dışı)",
    message: "Bot devre dışı: Hera — başka bir bot seç",
  });
  assert.equal(automationAgentTargetStatus(
    { kind: "agent", agentId: "hera" },
    [{ id: "hera", name: "Hera", disabled: false }],
  ), null);
});

test("missed tolerance gives the scheduled local time and explanation", () => {
  const scheduledFor = new Date(2026, 8, 29, 4, 0).toISOString();
  const expectedTime = new Intl.DateTimeFormat("tr-TR", { hour: "2-digit", minute: "2-digit" }).format(new Date(scheduledFor));
  assert.equal(
    runDetailReason({ reason: "missed_tolerance", scheduled_for: scheduledFor }),
    `${expectedTime} kaçırıldı — o saatte bilgisayar ya da uygulama kapalıydı`,
  );
  assert.equal(runDetailReason({ reason: "target_agent_missing", agent_id: "orchestrator" }), "Bot bulunamadı: orchestrator");
  assert.equal(runDetailReason({ reason: "target_agent_disabled", agent_id: "hera" }), "Bot devre dışı: hera");
});

test("a missing or disabled selected agent blocks automation save", () => {
  const form = {
    ...emptyAutomationForm({ kind: "agent", agentId: "orchestrator" }),
    name: "Eski otomasyon",
    projectId: 4,
    prompt: "Özetle.",
  };
  assert.deepEqual(validateAutomationForm(form, "loop", "connected", undefined, "connected", []), {
    tab: "general",
    message: "Bot bulunamadı: orchestrator — başka bir bot seç",
  });
  assert.deepEqual(validateAutomationForm({ ...form, target: { kind: "agent", agentId: "hera" } }, "loop", "connected", undefined, "connected", [
    { id: "hera", name: "Hera", disabled: true },
  ]), {
    tab: "general",
    message: "Bot devre dışı: Hera — başka bir bot seç",
  });
});

test("automation menu item clicks and activation keys do not open the row", () => {
  let rowOpened = false;
  let propagationStopped = false;
  const clickEvent = { stopPropagation: () => { propagationStopped = true; } };

  stopAutomationActionClickPropagation(clickEvent);
  if (!propagationStopped) rowOpened = true;
  assert.equal(rowOpened, false);

  for (const key of ["Enter", " "]) {
    propagationStopped = false;
    stopAutomationActionKeyPropagation({ key, stopPropagation: () => { propagationStopped = true; } });
    if (!propagationStopped) rowOpened = true;
    assert.equal(rowOpened, false, `${key} should stay within the menu item`);
  }
});

test("shared change stream parses task, rule, ready, and reset frames", () => {
  assert.deepEqual(parseChangeStreamLine('data: {"id":12,"collection":"tasks","entity_id":"91","kind":"updated","created_at":"2026-09-30T10:00:00.000Z"}'), {
    type: "change",
    change: { cursor: 12, collection: "tasks", entityId: "91", kind: "updated", at: "2026-09-30T10:00:00.000Z" },
  });
  assert.deepEqual(parseChangeStreamLine('data: {"id":13,"collection":"rules","entity_id":"7","kind":"updated","created_at":"2026-09-30T10:00:00.000Z"}', "change"), {
    type: "change",
    change: { cursor: 13, collection: "rules", entityId: "7", kind: "updated", at: "2026-09-30T10:00:00.000Z" },
  });
  assert.deepEqual(parseChangeStreamLine('data: {"cursor":15}', "ready"), {
    type: "ready",
    cursor: 15,
  });
  assert.deepEqual(parseChangeStreamLine('data: {"cursor":16}', "reset"), {
    type: "reset",
    cursor: 16,
  });
  assert.equal(parseChangeStreamLine("event: change"), null);
  assert.equal(parseChangeStreamLine("data: invalid"), null);
});

test("automation subscription debounces relevant changes and cancels its stream", async () => {
  let sendLine;
  let cancelled = false;
  let refreshCount = 0;
  const fakeApiStream = (_service, _method, _path, _body, onLine) => {
    sendLine = onLine;
    return { done: new Promise(() => {}), cancel: async () => { cancelled = true; } };
  };
  const unsubscribe = subscribeToAutomationChanges(fakeApiStream, () => { refreshCount += 1; });

  sendLine('data: {"id":20,"collection":"agents","entity_id":"hera","kind":"updated"}');
  sendLine('data: {"id":21,"collection":"tasks","entity_id":"91","kind":"updated"}');
  sendLine('data: {"id":22,"collection":"rules","entity_id":"7","kind":"updated"}');
  await new Promise((resolve) => setTimeout(resolve, 240));

  assert.equal(refreshCount, 1);
  unsubscribe();
  assert.equal(cancelled, true);
});

test("backend rule fixtures validate v2 form name-only edits", async () => {
  for (const rule of reviewRuleFixtures.filter((fixture) => !fixture.expected_rejection)) {
    const form = formFromRule(rule);
    const changed = { ...form, name: `${rule.name} edited` };
    const body = patchAutomationPayload(changed, rule, "UTC");
    const hasDiscordDelivery = rule.delivery_targets.some((target) => target.type === "connector" && target.skill_id === "discord-account");
    const discordStatus = hasDiscordDelivery ? "disconnected" : "connected";

    assert.deepEqual(body, { name: `${rule.name} edited` }, rule.name);
    assert.deepEqual(
      validateAutomationForm(
        changed,
        body.mode ?? rule.mode,
        "disconnected",
        rule.trigger_config,
        discordStatus,
        rule.expected_missing_target_agent_recovery ? [] : undefined,
        rule,
      ),
      hasDiscordDelivery ? { tab: "resources", message: "Discord bağlı değil — Özelleştir > Bağlantılar'dan bağla" } : null,
      rule.name,
    );

    if (rule.expected_missing_target_agent_recovery) {
      assert.deepEqual(
        validateAutomationForm(
          { ...changed, enabled: true },
          rule.mode,
          "connected",
          rule.trigger_config,
          "connected",
          [],
          rule,
        ),
        { tab: "general", message: "Bot bulunamadı: orchestrator — başka bir bot seç" },
      );
      assert.deepEqual(
        validateAutomationForm(
          { ...changed, target: { kind: "agent", agentId: "nova" } },
          rule.mode,
          "connected",
          rule.trigger_config,
          "connected",
          [],
          rule,
        ),
        { tab: "general", message: "Bot bulunamadı: nova — başka bir bot seç" },
      );
      assert.equal(
        validateAutomationForm(
          { ...changed, enabled: true },
          rule.mode,
          "connected",
          rule.trigger_config,
          "connected",
          [],
          { ...rule, enabled: true },
        ),
        null,
      );

      const disabledSave = await submitAutomationSave(
        changed,
        rule,
        "UTC",
        "connected",
        async () => ({ id: rule.id }),
        "connected",
        [],
      );
      assert.equal(disabledSave.validation, null);
      assert.deepEqual(disabledSave.saved, { id: rule.id });

      const enableSave = await submitAutomationSave(
        { ...changed, enabled: true },
        rule,
        "UTC",
        "connected",
        async () => assert.fail("unavailable target must not be submitted on activation"),
        "connected",
        [],
      );
      assert.deepEqual(enableSave.validation, {
        tab: "general",
        message: "Bot bulunamadı: orchestrator — başka bir bot seç",
      });
      assert.equal(enableSave.saved, null);
    }

    if (rule.mode === "single") {
      const projectAttempt = { ...changed, projectId: 1 };
      const projectAttemptBody = patchAutomationPayload(projectAttempt, rule, "UTC");
      assert.deepEqual(projectAttemptBody, body, `${rule.name}: single rules must not send project_id`);
      assert.equal(validateAutomationForm(projectAttempt, rule.mode, "disconnected", rule.trigger_config, discordStatus), null, rule.name);
    }
  }
});

test("model targets round-trip through saved forms, patches, creation payloads and draft seeds", () => {
  const rule = reviewRuleFixtures.find((fixture) => fixture.target_model);
  assert.ok(rule, "shared fixtures include a full model target");
  const form = formFromRule(rule);
  assert.deepEqual(form.target, {
    kind: "brand",
    brand: "claude",
    model: "claude-opus-4-1-20250805",
    accountId: "claude-1",
    effort: "high",
    fast: true,
  });

  const changed = { ...form, target: { ...form.target, model: "claude-sonnet-4-5-20250929", effort: "medium", fast: false } };
  assert.deepEqual(patchAutomationPayload(changed, rule, "UTC"), {
    requested_agent_id: null,
    target_agent_id: null,
    target_brand: "claude",
    target_model: "claude-sonnet-4-5-20250929",
    target_account_id: "claude-1",
    target_effort: "medium",
    target_fast: false,
  });
  assert.deepEqual(createAutomationPayload(form, "UTC"), {
    name: form.name,
    enabled: true,
    trigger_kind: "schedule",
    trigger_config: rule.trigger_config,
    prompt: form.prompt,
    requested_agent_id: null,
    mode: "loop",
    project_id: 1,
    target_agent_id: null,
    target_brand: "claude",
    target_model: "claude-opus-4-1-20250805",
    target_account_id: "claude-1",
    target_effort: "high",
    target_fast: true,
    runner: "server",
    pre_approved: [],
    sources: [],
    delivery_targets: [],
    timezone: "UTC",
  });

  const draftRoute = draftAutomationRoute(form.target, {
    name: "Taslak",
    prompt: "Projeyi incele.",
    trigger_config: rule.trigger_config,
    project_id: 1,
    sources: [],
    delivery_targets: [],
  }, "her sabah incele");
  assert.deepEqual(draftRoute.seed.target, form.target);
});

test("model labels identify the exact model while legacy brand targets explain persona resolution", () => {
  assert.equal(
    automationTargetLabel({ kind: "brand", brand: "claude", model: "claude-opus-4-1-20250805", effort: "high", fast: true }, [], [{ id: "claude", label: "Claude" }]),
    "Claude · claude-opus-4-1-20250805 · efor high · hızlı mod",
  );
  assert.equal(
    automationTargetLabel({ kind: "brand", brand: "claude" }, [], [{ id: "claude", label: "Claude" }]),
    "Claude (rastgele Claude botu)",
  );
});

test("single rules omit project_id until choosing a target promotes them to loop", () => {
  const rule = reviewRuleFixtures.find((fixture) => fixture.mode === "single");
  const form = formFromRule(rule);
  const projectAttempt = { ...form, projectId: 1 };
  assert.equal(automationModeForForm(projectAttempt, rule), "single");
  assert.equal(patchAutomationPayload(projectAttempt, rule, "UTC").project_id, undefined);

  const targetSelected = { ...projectAttempt, target: { kind: "agent", agentId: "nova" } };
  assert.equal(automationModeForForm(targetSelected, rule), "loop");
  const promotedBody = patchAutomationPayload(targetSelected, rule, "UTC");
  assert.equal(promotedBody.mode, "loop");
  assert.equal(promotedBody.project_id, 1);
});

test("clean automation forms reload external updates and dirty forms block stale saves", () => {
  const rule = reviewRuleFixtures[0];
  const baseForm = formFromRule(rule);
  const baseline = JSON.stringify(baseForm);
  const remoteRule = {
    ...rule,
    name: "Sunucuda değişti",
    prompt: "Güncel görev metni",
    updated_at: "2026-01-01T00:00:01.000Z",
  };

  const cleanResult = reconcileAutomationFormWithRule(baseForm, baseline, rule.updated_at, remoteRule);
  assert.equal(cleanResult.reloaded, true);
  assert.equal(cleanResult.form.name, remoteRule.name);
  assert.equal(cleanResult.form.prompt, remoteRule.prompt);
  assert.equal(cleanResult.baseline, JSON.stringify(cleanResult.form));
  assert.equal(cleanResult.baseUpdatedAt, remoteRule.updated_at);
  assert.equal(cleanResult.conflicted, false);

  const staleResult = reconcileAutomationFormWithRule(baseForm, baseline, rule.updated_at, {
    ...remoteRule,
    name: "Eski sunucu yanıtı",
    updated_at: "2025-12-31T23:59:59.000Z",
  });
  assert.equal(staleResult.reloaded, false);
  assert.equal(staleResult.form.name, rule.name);

  const localForm = { ...baseForm, name: "Yerel değişiklik" };
  const dirtyResult = reconcileAutomationFormWithRule(localForm, baseline, rule.updated_at, remoteRule);
  const conflicted = automationFormHasExternalUpdate(
    JSON.stringify(localForm) !== baseline,
    remoteRule.updated_at,
    rule.updated_at,
  );
  assert.equal(dirtyResult.reloaded, false);
  assert.deepEqual(dirtyResult.form, localForm);
  assert.equal(dirtyResult.conflicted, true);
  assert.equal(conflicted, true);
  assert.equal(automationSaveDisabled(false, conflicted), true);
});

test("automation editor distinguishes loading, missing and failed rules without affecting new drafts", () => {
  assert.equal(automationRuleLoadState(12, false, false, null), "loading");
  assert.equal(automationRuleLoadState(12, false, false, "Sunucu yanıt vermedi"), "error");
  assert.equal(automationRuleLoadState(12, true, false, null), "missing");
  assert.equal(automationRuleLoadState(12, true, true, null), "ready");
  assert.equal(automationRuleLoadState("new", false, false, null), "ready");

  assert.equal(automationSaveDisabled(false, false, true), true);
  assert.equal(automationSaveDisabled(false, false), false);
});

test("a slow list response cannot erase a rule created after that request started", async () => {
  const gate = createAutomationRuleListRequestGate();
  let resolveList;
  const slowList = new Promise((resolve) => { resolveList = resolve; });
  const requestSequence = beginAutomationRuleListRequest(gate);
  let rules = null;
  const applyingResponse = slowList.then((rows) => {
    rules = applyAutomationRuleListResponse(gate, requestSequence, rules, rows);
  });
  const createdRule = { id: 91, name: "Yeni rutin" };

  recordAutomationRuleListMutation(gate);
  rules = upsertAutomationRule(rules, createdRule);
  resolveList([]);
  await applyingResponse;

  assert.deepEqual(rules, [createdRule]);
  assert.equal(automationRuleLoadState(91, true, rules.some((rule) => rule.id === 91), null), "ready");
});

test("a slow old run summary cannot overwrite a faster new response", async () => {
  const gate = createAutomationRequestSequenceGate();
  let resolveOld;
  let summary = null;
  const oldResponse = new Promise((resolve) => { resolveOld = resolve; });
  const oldSequence = beginAutomationRequest(gate);
  const applyOldResponse = oldResponse.then((response) => {
    if (isCurrentAutomationRequestResponse(gate, oldSequence)) summary = response;
  });

  const newSequence = beginAutomationRequest(gate);
  const newResponse = { label: "new summary" };
  if (isCurrentAutomationRequestResponse(gate, newSequence)) summary = newResponse;
  resolveOld({ label: "old summary" });
  await applyOldResponse;

  assert.deepEqual(summary, newResponse);
});

test("manual run controls explain the saved enabled state and unsaved form state", () => {
  assert.equal(automationRunDisabledReason(false), "Önce etkinleştir");
  assert.equal(automationRunDisabledReason(true, true), "Önce değişiklikleri kaydet");
  assert.equal(automationRunDisabledReason(true), null);
});

test("disconnected Discord is unavailable and blocks a name-only save before its request", async () => {
  const rule = reviewRuleFixtures.find(({ id }) => id === 513);
  const form = formFromRule(rule);
  const changed = { ...form, name: "Discord hedefini koru" };
  let requestCount = 0;

  assert.equal(discordDeliveryDisabled("disconnected"), true);
  assert.equal(discordDeliveryDisabled("connected"), false);
  assert.equal(discordDeliveryUnavailableMessage("disconnected"), "Discord bağlı değil — Özelleştir > Bağlantılar'dan bağla");
  assert.deepEqual(deliveryTargetsForAutomation(changed), rule.delivery_targets);
  assert.deepEqual(removeConnectorDestination(form, "discord-account", 0).connectorDestinations, {});

  const result = await submitAutomationSave(changed, rule, "UTC", "disconnected", async () => {
    requestCount += 1;
    return {};
  }, "disconnected");

  assert.deepEqual(result.payload, { name: "Discord hedefini koru" });
  assert.deepEqual(result.validation, { tab: "resources", message: "Discord bağlı değil — Özelleştir > Bağlantılar'dan bağla" });
  assert.equal(result.saved, null);
  assert.equal(requestCount, 0);
  assert.deepEqual(automationServerValidationError(changed, "general", "Discord teslim hedefi geçersiz."), {
    tab: "resources",
    message: "Discord teslim hedefi geçersiz.",
  });
});

test("event choices list supported legacy events and only offer Gmail for sourced email", () => {
  assert.deepEqual(AUTOMATION_EVENT_OPTIONS.map(({ name }) => name), [
    "task.finished",
    "task.failed",
    "email.received",
  ]);
  assert.equal(automationEventOptions("custom.legacy").at(-1)?.name, "custom.legacy");
  assert.equal(automationEventOptions(undefined, false).find(({ name }) => name === "email.received")?.disabled, true);
  assert.equal(automationEventOptions(undefined, true).find(({ name }) => name === "email.received")?.disabled, false);
  const skills = [{ id: "gmail-account", name: "Gmail" }, { id: "calendar", name: "Calendar" }];
  assert.deepEqual(automationEventSourceOptions(skills, "agent", "connected").map(({ id }) => id), ["gmail-account"]);
  assert.deepEqual(automationEventSourceOptions(skills, "agent", "disconnected"), []);
  assert.deepEqual(automationEventSourceOptions(skills, "brand", "connected"), []);
  const newlySourced = {
    ...formFromRule(reviewRuleFixtures.find(({ id }) => id === 505)),
    target: { kind: "agent", agentId: "hera" },
    projectId: 1,
    trigger: { type: "event", name: "email.received", source_skill_id: "gmail-account" },
  };
  assert.deepEqual(validateAutomationForm(newlySourced, "loop", "disconnected"), {
    tab: "resources",
    message: "Gmail kaynağını kullanmak için önce Gmail'e bağlanın.",
  });
});

test("source-free events remain valid for a targetless single rule", () => {
  const sourceFreeForm = {
    ...formFromRule(reviewRuleFixtures.find(({ id }) => id === 505)),
    trigger: { type: "event", name: "task.finished" },
  };
  const legacyEmailRule = reviewRuleFixtures.find(({ id }) => id === 512);
  const legacyEmailForm = formFromRule(legacyEmailRule);

  assert.equal(validateAutomationForm(sourceFreeForm, "single", "connected"), null);
  assert.equal(validateAutomationForm(legacyEmailForm, "single", "disconnected", legacyEmailRule.trigger_config), null);
  assert.deepEqual(validateAutomationForm({ ...sourceFreeForm, trigger: { type: "event", name: "email.received" } }, "single", "connected"), { tab: "resources", message: "Kaynak seçilmeli." });
});

test("selecting a sourced event adds the backend-required loop target and server runner", () => {
  const rule = reviewRuleFixtures.find(({ id }) => id === 505);
  const form = {
    ...formFromRule(rule),
    target: { kind: "agent", agentId: "hera" },
    projectId: 1,
    trigger: { type: "event", name: "email.received", source_skill_id: "gmail-account" },
    sources: [{ type: "skill", skill_id: "gmail-account" }],
  };
  const body = patchAutomationPayload(form, rule, "UTC");

  assert.equal(body.mode, "loop");
  assert.equal(body.runner, "server");
  assert.equal(body.target_agent_id, "hera");
  assert.equal(validateAutomationForm(form, body.mode, "connected", rule.trigger_config), null);
});

test("draft flow opens an unsaved editor with the chosen target and returned draft", () => {
  const target = { kind: "agent", agentId: "hera" };
  const draft = {
    name: "Sabah brifingi",
    prompt: "Açık işleri sırala.",
    trigger_config: { type: "daily", at: "09:00" },
    project_id: 4,
    sources: [{ type: "open_work" }],
    delivery_targets: [{ type: "agent_chat" }],
    warning: "Kaydetmeden önce gözden geçir.",
  };

  assert.deepEqual(draftAutomationRoute(target, draft, "Her sabah açık işleri özetle."), {
    page: "automations",
    automationId: "new",
    seed: {
      target,
      draft,
      draftText: "Her sabah açık işleri özetle.",
      warning: draft.warning,
    },
  });
});

test("each manual run sends a fresh Idempotency-Key to its rule endpoint", async () => {
  const requests = [];
  const send = async (path, idempotencyKey) => {
    requests.push({ path, idempotencyKey });
    return { run: { outcome: "created" } };
  };

  await sendAutomationRunRequest(12, send);
  await sendAutomationRunRequest(12, send);

  assert.deepEqual(requests.map(({ path }) => path), ["/rules/12/run", "/rules/12/run"]);
  assert.ok(requests.every(({ idempotencyKey }) => idempotencyKey.length > 0));
  assert.notEqual(requests[0]?.idempotencyKey, requests[1]?.idempotencyKey);
});

test("loading and saving a rule preserves all Discord delivery destinations", () => {
  const rule = {
    id: 21,
    name: "Discord özeti",
    enabled: true,
    trigger_kind: "schedule",
    trigger_config: { type: "daily", at: "09:00" },
    prompt: "Özetle.",
    requested_agent_id: null,
    mode: "loop",
    project_id: 4,
    target_agent_id: "hera",
    target_brand: null,
    runner: "server",
    pre_approved: [],
    sources: [],
    delivery_targets: [
      { type: "connector", skill_id: "discord-account", destination: "10001" },
      { type: "connector", skill_id: "discord-account", destination: "10002" },
    ],
    timezone: "Europe/Istanbul",
  };
  const form = formFromRule(rule);
  const payload = createAutomationPayload(form, rule.timezone);
  const updatePayload = patchAutomationPayload({ ...form, name: "Discord özeti güncellendi" }, rule, rule.timezone);

  assert.deepEqual(form.connectorDestinations["discord-account"], ["10001", "10002"]);
  assert.deepEqual(payload.delivery_targets.filter((target) => target.type === "connector" && target.skill_id === "discord-account").map((target) => target.destination), ["10001", "10002"]);
  assert.equal("delivery_targets" in updatePayload, false);
});

test("editing only a name preserves a saved rule timezone, while schedule edits use this computer's timezone", () => {
  const rule = {
    id: 22,
    name: "Zamanlı özet",
    enabled: true,
    trigger_kind: "schedule",
    trigger_config: { type: "daily", at: "09:00" },
    prompt: "Özetle.",
    requested_agent_id: null,
    mode: "loop",
    project_id: 4,
    target_agent_id: "hera",
    target_brand: null,
    runner: "server",
    pre_approved: [],
    sources: [],
    delivery_targets: [],
    timezone: "America/New_York",
  };
  const form = formFromRule(rule);
  const nameOnly = patchAutomationPayload({ ...form, name: "Yeni ad" }, rule, "Europe/Istanbul");
  const scheduleEdit = patchAutomationPayload({ ...form, trigger: { type: "daily", at: "10:00" } }, rule, "Europe/Istanbul");

  assert.equal("timezone" in nameOnly, false);
  assert.equal(nameOnly.name, "Yeni ad");
  assert.equal(automationScheduleChanged({ type: "event", name: "email.received", source_skill_id: "mail-a" }, { type: "event", name: "email.received", source_skill_id: "mail-b" }), false);
  assert.equal(automationScheduleChanged({ type: "weekly", at: "09:00", days: ["mon", "tue"] }, { type: "weekly", at: "09:00", days: ["tue", "mon"] }), false);
  assert.equal(scheduleEdit.timezone, "Europe/Istanbul");
});

test("Gmail event and status sources require a connected Gmail connector and fixed agent", () => {
  const skills = [{ id: "gmail-account", name: "Gmail connector" }, { id: "linear", name: "Linear" }];

  assert.deepEqual(automationTriggerSourceOptions(skills, "agent", "connected").map((skill) => skill.id), ["gmail-account", "linear"]);
  assert.deepEqual(automationTriggerSourceOptions(skills, "agent", "disconnected").map((skill) => skill.id), ["linear"]);
  assert.deepEqual(automationTriggerSourceOptions(skills, "brand", "connected"), []);
  assert.deepEqual(automationTriggerSourceOptions(skills, null, "connected"), []);
  assert.equal(normalizeAutomationTriggerSource({ type: "status", name: "email.unread", source_skill_id: "gmail-account", every_minutes: 60, remind_while_true: false }, "agent", "disconnected").source_skill_id, "");
  assert.equal("source_skill_id" in normalizeAutomationTriggerSource({ type: "event", name: "email.received", source_skill_id: "linear" }, "brand", "connected"), false);
});

test("changing agents drops only sources and delivery selections the new agent cannot access", () => {
  const form = {
    ...emptyAutomationForm({ kind: "agent", agentId: "old-agent" }),
    agentChat: false,
    trigger: { type: "event", name: "email.received", source_skill_id: "old-mail" },
    sources: [
      { type: "open_work" },
      { type: "memory", scope: "user" },
      { type: "memory", scope: "projects" },
      { type: "skill", skill_id: "old-mail" },
      { type: "skill", skill_id: "shared-skill" },
    ],
    connectorDestinations: {
      "discord-account": [" "],
      linear: ["team-inbox"],
    },
  };

  const changed = reconcileAutomationTarget(
    form,
    { kind: "agent", agentId: "new-agent" },
    ["projects"],
    ["shared-skill", "discord-account"],
    "connected",
  );

  assert.deepEqual(changed.form.sources, [
    { type: "open_work" },
    { type: "memory", scope: "projects" },
    { type: "skill", skill_id: "shared-skill" },
  ]);
  assert.equal(changed.form.trigger.type, "event");
  assert.equal("source_skill_id" in changed.form.trigger, false);
  assert.deepEqual(changed.form.connectorDestinations, { "discord-account": [" "] });
  assert.equal(changed.form.agentChat, false);
  assert.equal(createAutomationPayload(changed.form, "UTC").delivery_targets.some((target) => target.type === "agent_chat"), false);
  assert.equal(changed.triggerSourceUnavailable, true);
  assert.equal(changed.removedSourceCount, 2);
  assert.equal(changed.removedDeliveryCount, 1);

  const brandChanged = reconcileAutomationTarget(
    { ...form, connectorDestinations: { linear: ["team-inbox"] } },
    { kind: "brand", brand: "anthropic" },
    [],
    [],
    "connected",
  );
  assert.deepEqual(brandChanged.form.connectorDestinations, {});
  assert.equal(brandChanged.form.agentChat, false);
  assert.equal(brandChanged.removedDeliveryCount, 1);

  const agentFromBrand = reconcileAutomationTarget(
    brandChanged.form,
    { kind: "agent", agentId: "new-agent" },
    [],
    [],
    "connected",
  );
  assert.equal(agentFromBrand.form.agentChat, true);

  const retained = reconcileAutomationTarget(
    { ...form, connectorDestinations: { ...form.connectorDestinations, "discord-account": ["channel-1"] } },
    { kind: "agent", agentId: "new-agent" },
    ["projects"],
    ["old-mail", "shared-skill", "discord-account", "linear"],
    "connected",
  );
  assert.equal(retained.triggerSourceUnavailable, false);
  assert.equal(retained.form.trigger.source_skill_id, "old-mail");
  assert.deepEqual(retained.form.connectorDestinations, { "discord-account": ["channel-1"], linear: ["team-inbox"] });
  assert.equal(retained.removedDeliveryCount, 0);
});

test("unsupported connector destinations can be removed without editing their values", () => {
  const form = {
    ...emptyAutomationForm({ kind: "agent", agentId: "hera" }),
    connectorDestinations: { linear: ["team-inbox", "ops-room"], "discord-account": ["10001"] },
  };

  assert.deepEqual(removeConnectorDestination(form, "linear", 0).connectorDestinations, {
    linear: ["ops-room"],
    "discord-account": ["10001"],
  });
  const firstRemoval = removeConnectorDestination(form, "linear", 0);
  assert.deepEqual(removeConnectorDestination(firstRemoval, "linear", 0).connectorDestinations, {
    "discord-account": ["10001"],
  });
  assert.deepEqual(form.connectorDestinations.linear, ["team-inbox", "ops-room"]);
});

test("a checked delivery without a destination blocks save and routes to Resources", () => {
  const form = {
    ...emptyAutomationForm({ kind: "agent", agentId: "hera" }),
    name: "Boş teslim",
    projectId: 4,
    prompt: "Görevi yap.",
    connectorDestinations: { "discord-account": [" "] },
  };
  const error = validateAutomationForm(form, "loop", "connected");

  assert.deepEqual(error, { tab: "resources", message: "Discord teslimatı için kanal kimliği gerekli." });
});

test("only backend-sendable targets are selectable and saved unsupported targets stay read-only", () => {
  const rule = {
    id: 31,
    name: "Eski connector hedefi",
    enabled: true,
    trigger_kind: "schedule",
    trigger_config: { type: "daily", at: "09:00" },
    prompt: "Özetle.",
    requested_agent_id: null,
    mode: "loop",
    project_id: 4,
    target_agent_id: "hera",
    target_brand: null,
    runner: "server",
    pre_approved: [],
    sources: [],
    delivery_targets: [
      { type: "connector", skill_id: "discord-account", destination: "10001" },
      { type: "connector", skill_id: "linear", destination: "team-inbox" },
    ],
    timezone: "Europe/Istanbul",
  };
  const form = formFromRule(rule);
  const skills = [
    { id: "discord-account", name: "Discord" },
    { id: "linear", name: "Linear" },
  ];
  const deliveryTargets = deliveryTargetsForAutomation(form);
  const connectorTargets = rule.delivery_targets.filter((target) => target.type === "connector");
  const destinationRows = connectorTargets.map(({ skill_id, destination }) => ({ skill_id, destination }));

  assert.deepEqual(CONNECTOR_DELIVERY_SKILL_IDS, ["discord-account"]);
  assert.deepEqual(selectableDeliverySkillIds(skills, form), ["discord-account"]);
  assert.deepEqual(unsupportedDeliveryTargets(form), [{ skill_id: "linear", destination: "team-inbox" }]);
  assert.deepEqual(deliveryTargets.filter((target) => target.type === "connector"), connectorTargets);
  const brandForm = { ...form, target: { kind: "brand", brand: "anthropic" } };
  assert.deepEqual(unsupportedDeliveryTargets(brandForm), destinationRows);
  assert.deepEqual(deliveryTargetsForAutomation(brandForm), connectorTargets);
});

test("a single rule that changes target validates the outgoing loop body before any request", async () => {
  const rule = {
    id: 41,
    name: "Tek iş",
    enabled: true,
    trigger_kind: "schedule",
    trigger_config: { type: "daily", at: "09:00" },
    prompt: "Görevi yap.",
    requested_agent_id: "hera",
    mode: "single",
    project_id: null,
    target_agent_id: null,
    target_brand: null,
    runner: "desktop",
    pre_approved: [],
    sources: [],
    delivery_targets: [],
    timezone: "UTC",
  };
  const form = { ...formFromRule(rule), target: { kind: "agent", agentId: "nova" } };
  let requestCount = 0;
  const result = await submitAutomationSave(form, rule, "UTC", "connected", async () => {
    requestCount += 1;
    return {};
  });

  assert.equal(result.payload.mode, "loop");
  assert.deepEqual(result.validation, { tab: "general", message: "Bu otomasyon için bir proje seçilmeli." });
  assert.equal(result.saved, null);
  assert.equal(requestCount, 0);
});

test("run origin labels cover backend origins and keep device names as manual", () => {
  assert.equal(runOriginLabel({ origin: "schedule", event_name: null }), "Zamanlama");
  assert.equal(runOriginLabel({ origin: "event", event_name: "email.received" }), "Olay · email.received");
  assert.equal(runOriginLabel({ origin: "status", event_name: "email.unread" }), "Durum");
  assert.equal(runOriginLabel({ origin: "legacy", event_name: null }), "Elle");
  assert.equal(runOriginLabel({ origin: "manual", event_name: null }), "Elle");
  assert.equal(runOriginLabel({ origin: "Laptop cihazı", event_name: null }), "Elle");
});

test("expanding a run requests its SQL-limited preview from the rule run route", async () => {
  const requests = [];
  const request = async (path) => {
    requests.push(path);
    return {
      task_id: 72,
      status: "done",
      output_preview: "Görev raporu",
      output_truncated: true,
      error_preview: "",
      error_truncated: false,
    };
  };

  assert.equal(requestRuleRunOutput(7, 19, false, request), null);
  assert.deepEqual(requests, []);
  const response = await requestRuleRunOutput(7, 19, true, request);
  assert.equal(response.output_preview, "Görev raporu");
  assert.equal(response.output_truncated, true);
  assert.deepEqual(requests, ["/rules/7/runs/19/output"]);
  await requestRuleRunOutput(7, 19, true, request);
  assert.deepEqual(requests, ["/rules/7/runs/19/output", "/rules/7/runs/19/output"]);
  assert.equal(formatAutomationRunPreview(response.output_preview, response.output_truncated), "Görev raporu… (kısaltıldı)");
  assert.equal(formatAutomationRunPreview("short output", false), "short output");
});

test("run output refresh key changes with task status and update time", () => {
  const initialKey = automationRunOutputCacheKey({ task_status: "running", task_updated_at: "2026-09-29T09:00:00.000Z" });
  assert.notEqual(automationRunOutputCacheKey({ task_status: "done", task_updated_at: "2026-09-29T09:00:00.000Z" }), initialKey);
  assert.notEqual(automationRunOutputCacheKey({ task_status: "running", task_updated_at: "2026-09-29T09:00:01.000Z" }), initialKey);
  assert.equal(isAutomationTaskInProgress("pending"), true);
  assert.equal(isAutomationTaskInProgress("running"), true);
  assert.equal(isAutomationTaskInProgress("paused"), true);
  assert.equal(isAutomationTaskInProgress("done"), false);
});
