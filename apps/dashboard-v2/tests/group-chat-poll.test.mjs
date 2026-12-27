import assert from "node:assert/strict";
import test from "node:test";
import {
  groupMessagesAfterSeq,
  groupMessagesToRecheck,
  groupSidebarChangedSincePoll,
  mergeGroupMessages,
} from "../src/components/app/group-chat-poll.ts";

function group(participants) {
  return { participants };
}

function participant(agent_id, left_at = null, running = false, running_turn_id) {
  return { agent_id, left_at, running, running_turn_id };
}

function message(seq) {
  return { seq, agent_id: "coder", type: "message", content: `message-${seq}` };
}

test("unready messages are refreshed and replaced by their ready version", () => {
  const pending = [{ ...message(1), turn_id: "turn-a", files_ready: false }];
  assert.deepEqual(groupMessagesToRecheck(pending), pending);

  const ready = { ...pending[0], files_ready: true, files: [{ path: "notes.md", insertions: 3, deletions: 1 }] };
  const merged = mergeGroupMessages(pending, [ready]);
  assert.deepEqual(merged, [ready]);
  assert.deepEqual(groupMessagesToRecheck(merged), []);
});

test("new message cursor advances past an unready message across 500-message pages", () => {
  const pending = [{ ...message(1), turn_id: "turn-a", files_ready: false }];
  assert.equal(groupMessagesAfterSeq(pending), 1);

  const firstPage = Array.from({ length: 500 }, (_, index) => message(index + 2));
  const afterFirstPage = mergeGroupMessages(pending, firstPage);
  assert.equal(groupMessagesAfterSeq(afterFirstPage), 501);
  assert.deepEqual(groupMessagesToRecheck(afterFirstPage).map(({ seq }) => seq), [1]);

  const afterSecondPage = mergeGroupMessages(afterFirstPage, [message(502)]);
  assert.equal(groupMessagesAfterSeq(afterSecondPage), 502);
});

test("poll changes ignore repeated messages and participant activity-only updates", () => {
  const current = group([participant("amadeus", null, false), participant("coder", null, false)]);
  const fresh = group([participant("amadeus", null, true), participant("coder", null, false)]);
  assert.equal(groupSidebarChangedSincePoll(current, fresh, [message(1)], [message(1)]), false);
});

test("poll changes include each newly received message once", () => {
  const current = group([participant("amadeus")]);
  assert.equal(groupSidebarChangedSincePoll(current, current, [message(1)], [message(2)]), true);
  assert.equal(groupSidebarChangedSincePoll(current, current, [message(1), message(2)], [message(2)]), false);
});

test("poll changes include participant joins, leaves, and rejoins", () => {
  const current = group([participant("amadeus"), participant("coder")]);
  assert.equal(groupSidebarChangedSincePoll(current, group([...current.participants, participant("reviewer")]), [], []), true);
  assert.equal(groupSidebarChangedSincePoll(current, group([participant("amadeus"), participant("coder", "2026-10-01T00:00:00Z")]), [], []), true);
  assert.equal(groupSidebarChangedSincePoll(
    group([participant("amadeus"), participant("coder", "2026-10-01T00:00:00Z")]),
    current,
    [],
    [],
  ), true);
});
