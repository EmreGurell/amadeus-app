import assert from "node:assert/strict";
import test from "node:test";
import { newestFirst, parseSubagentNotice, seenSubagentNotices, subagentDelivery, subagentNoticeLine, subagentNoticeWatch, type SubagentNews } from "./subagent-delivery.ts";
import type { TranscriptItem } from "./transcript.ts";

const AT = "2026-12-10T09:00:00Z";
const source = { kind: "agent", id: "coder", name: "Coder" };
// The shapes of the gateway's session log (H7.3e-1a), the empty retry_at of every stream event included.
const notice = (fields: object = {}) => ({ type: "user_notice", payload: { type: "user_notice", id: "ntc_1", title: "Durum", message: "yarısı bitti",
  at: AT, source, retry_at: "0001-01-01T00:00:00Z", ...fields } });
const file = (fields: object = {}) => ({ type: "user_file", payload: { type: "user_file", id: "fil_1", at: AT, caption: "rapor burada",
  files: [{ attachment_id: "a1", name: "rapor.md", mime: "text/markdown", size: 10 }], source, ...fields } });
const page = (fields: object = {}) => ({ type: "user_artifact", payload: { type: "user_artifact", id: "uar_1", at: AT, title: "Haftalık rapor",
  artifact_id: "art_0123456789abcdef", version: 1, attachment_id: "a".repeat(32), size: 51, source, ...fields } });

test("a sub-agent's deliveries are the main chat's items with the sender's name", () => {
  assert.deepEqual(subagentDelivery(notice(), "7"), { id: "7", kind: "user_notice", text: "yarısı bitti", noticeId: "ntc_1", title: "Durum", at: AT, sourceName: "Coder" });
  assert.deepEqual(subagentDelivery(file(), "8"), { id: "8", kind: "user_file", fileId: "fil_1", caption: "rapor burada", at: AT, sourceName: "Coder",
    attachments: [{ id: "a1", name: "rapor.md", kind: "text", mime: "text/markdown", size: 10 }] });
  assert.deepEqual(subagentDelivery(page(), "9"), { id: "9", kind: "user_artifact", publishId: "uar_1", artifactId: "art_0123456789abcdef", version: 1,
    title: "Haftalık rapor", at: AT, sourceName: "Coder",
    attachments: [{ id: "a".repeat(32), name: "Haftalık rapor.html", kind: "text", mime: "text/html", size: 51 }] });
});

test("the sender's name is one line without invisible characters, bounded; one that is none is left out", () => {
  assert.equal(subagentDelivery(notice({ source: { name: "Co\u{202E}der\n\u{200B}Bir" } }), "1")?.sourceName, "Coder Bir");
  assert.equal([...subagentDelivery(notice({ source: { name: "ş".repeat(500) } }), "1")!.sourceName!].length, 60);
  for (const bad of [undefined, null, 5, "Coder", [], {}, { name: 5 }, { name: {} }, { name: " \u{200B} " }]) {
    const item = subagentDelivery(notice({ source: bad }), "1");
    assert.equal(item?.text, "yarısı bitti", JSON.stringify(bad));
    assert.equal("sourceName" in item!, false, JSON.stringify(bad));
  }
});

test("a damaged event is no item, and never an error", () => {
  for (const payload of [null, undefined, 5, "x", [], {}]) {
    for (const type of ["user_notice", "user_file", "user_artifact"]) assert.equal(subagentDelivery({ type, payload }, "1"), null, `${type} ${JSON.stringify(payload)}`);
  }
  for (const event of [notice({ message: {} }), notice({ message: " " }), file({ files: "x" }), file({ files: [null, { name: "a" }] }),
    page({ artifact_id: "x" }), page({ version: 99 }), page({ attachment_id: "../x" }), page({ size: 0 })]) {
    assert.equal(subagentDelivery(event, "1"), null, JSON.stringify(event));
  }
});

test("only the three kinds are read, by the log's type and not the payload's", () => {
  assert.equal(subagentDelivery({ type: "assistant.message", payload: notice().payload }, "1"), null);
  assert.equal(subagentDelivery({ type: "error", payload: { message: "x" } }, "1"), null);
  assert.equal(subagentDelivery({ ...notice(), payload: { ...notice().payload, type: "error" } }, "1")?.kind, "user_notice");
});

test("one delivered twice is one item", () => {
  for (const event of [notice(), file(), page()]) {
    const first = subagentDelivery(event, "1")!;
    assert.equal(subagentDelivery(event, "2", [first]), null);
  }
  assert.notEqual(subagentDelivery(notice({ id: "ntc_2" }), "2", [subagentDelivery(notice(), "1")!] as TranscriptItem[]), null);
});

test("last_notice is taken only with an id and a known kind", () => {
  assert.deepEqual(parseSubagentNotice({ id: "ntc_1", at: AT, kind: "notice", message: "gizli" }), { id: "ntc_1", at: AT, kind: "notice" });
  assert.deepEqual(parseSubagentNotice({ id: "uar_1", kind: "artifact", at: 5 }), { id: "uar_1", at: "", kind: "artifact" });
  for (const bad of [undefined, null, 5, "x", [], {}, { id: "", kind: "file" }, { id: 5, kind: "file" }, { id: "a" }, { id: "a", kind: "toString" },
    { id: "a", kind: {} }]) assert.equal(parseSubagentNotice(bad), undefined, JSON.stringify(bad));
});

test("the line says who sent what, never its content", () => {
  assert.equal(subagentNoticeLine("Coder", "notice"), "Coder haber verdi");
  assert.equal(subagentNoticeLine("Coder", "file"), "Coder dosya gönderdi");
  assert.equal(subagentNoticeLine("Co\u{202E}der\n", "artifact"), "Coder sayfa hazırladı");
  assert.equal(subagentNoticeLine("\u{200B}", "notice"), "Yardımcı bot haber verdi");
});

test("seen notices are kept by id, bounded, saved on a change only; unreadable storage counts as none", () => {
  const saved: number[] = [];
  let told = 0;
  const seen = seenSubagentNotices((ids) => saved.push(ids.length));
  const stop = seen.subscribe(() => { told += 1; });
  for (const bad of [null, "", "{", "5", "{}", "null", "[5, null]"]) seen.load(bad);
  assert.deepEqual([seen.ids(), told, saved], [[], 0, []]);
  seen.load('["n1", 5]');
  const before = seen.ids();
  seen.add("n1");
  assert.equal(seen.ids(), before);
  seen.add("n2");
  assert.deepEqual([seen.ids(), told, saved], [["n1", "n2"], 2, [2]]);
  stop();
  for (let index = 0; index < 600; index += 1) seen.add(`x${index}`);
  assert.equal(told, 2);
  assert.equal(seen.ids().length, 500);
  assert.equal(seen.ids().at(-1), "x599");
  assert.equal(seen.ids().includes("n1"), false);
});

const news = (agentId: string, id: string, at = AT): SubagentNews => ({ agentId, notice: { id, at, kind: "notice" } });

test("news is ordered newest first, unreadable times last", () => {
  const list = [news("a", "1", "2026-12-10T09:00:00Z"), news("b", "2", ""), news("c", "3", "2026-12-10T10:00:00Z")];
  assert.deepEqual(newestFirst(list).map((entry) => entry.agentId), ["c", "a", "b"]);
  assert.deepEqual(list.map((entry) => entry.agentId), ["a", "b", "c"]);
});

test("the first list of a chat is history; only what comes after is new, once", () => {
  const watch = subagentNoticeWatch();
  assert.deepEqual(watch.take("r1", [news("a", "n1")]), []);
  assert.deepEqual(watch.take("r1", [news("a", "n1")]), []);
  assert.deepEqual(watch.take("r1", [news("a", "n2"), news("b", "n3")]).map((entry) => entry.notice.id), ["n2", "n3"]);
  assert.deepEqual(watch.take("r1", [news("a", "n2"), news("b", "n3")]), []);
});

test("a first notice of a room that opened while the chat was on screen is new", () => {
  const watch = subagentNoticeWatch();
  assert.deepEqual(watch.take(null, []), []);
  assert.equal(watch.take("r1", [news("a", "n1")]).length, 1);
});

test("another chat starts over; the same chat under its new session id does not", () => {
  const watch = subagentNoticeWatch();
  watch.take("r1", [news("a", "n1")]);
  watch.restart();
  assert.deepEqual(watch.take("r2", [news("a", "n9")]), []);
  watch.restart();
  assert.deepEqual(watch.take("r2", [news("a", "n9"), news("b", "n10")]).map((entry) => entry.notice.id), ["n10"]);
  // Nothing known of a chat without a room says that the next one is the same.
  const empty = subagentNoticeWatch();
  empty.take(null, []);
  empty.restart();
  assert.deepEqual(empty.take("r3", [news("a", "n1")]), []);
});
