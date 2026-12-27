import { parseChatPermissionPreset, readChatPermissionPreset, resetPresetEndpointMemory, setPresetEndpointClock,
  writeLiveChatPreset } from "@/lib/permission-preset";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
const missing = (status: number) => Object.assign(new Error("not found"), { status });

beforeEach(() => { mocks.apiJson.mockReset(); resetPresetEndpointMemory(); });
afterEach(() => setPresetEndpointClock());

it("remembers an old gateway for the session: no further request to the preset endpoint, per gateway", async () => {
  mocks.apiJson.mockRejectedValueOnce(missing(404));
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toBeNull();
  expect(mocks.apiJson).toHaveBeenCalledOnce();

  // Read and write now skip the new endpoint entirely.
  await expect(readChatPermissionPreset({ sessionId: "chat-2" })).resolves.toBeNull();
  expect(mocks.apiJson).toHaveBeenCalledOnce();
  mocks.apiJson.mockResolvedValueOnce({});
  await writeLiveChatPreset("chat-1", "ask");
  expect(mocks.apiJson.mock.calls.map((call) => call[2])).toEqual(["/v1/chat/permission-preset?session_id=chat-1", "/v1/chat/approval-mode"]);
  await writeLiveChatPreset("chat-1", "plan");
  expect(mocks.apiJson).toHaveBeenCalledTimes(2);

  // Another gateway is not affected.
  mocks.apiJson.mockResolvedValueOnce({ preset: "ask", approval_mode: "ask", plan_mode: false });
  await expect(readChatPermissionPreset({ sessionId: "chat-1" }, "server-b")).resolves.toMatchObject({ preset: "ask" });
  expect(mocks.apiJson).toHaveBeenCalledTimes(3);
});

// Review fix 1, finding 4: a passing 404/405 must not turn the new endpoint off for the whole app session.
it("asks the new endpoint once again five minutes after the old-gateway mark, and renews or clears the mark", async () => {
  let now = 1_000_000;
  setPresetEndpointClock(() => now);
  const minute = 60_000;
  mocks.apiJson.mockRejectedValueOnce(missing(404));
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toBeNull();
  now += 5 * minute - 1;
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toBeNull();
  expect(mocks.apiJson).toHaveBeenCalledTimes(1);

  // Five minutes on: one more try; a 404 again renews the mark from now.
  now += 1;
  mocks.apiJson.mockRejectedValueOnce(missing(405));
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toBeNull();
  expect(mocks.apiJson).toHaveBeenCalledTimes(2);
  now += 5 * minute - 1;
  mocks.apiJson.mockResolvedValueOnce({});
  await writeLiveChatPreset("chat-1", "ask");
  expect(mocks.apiJson.mock.calls.at(-1)?.[2]).toBe("/v1/chat/approval-mode");
  expect(mocks.apiJson).toHaveBeenCalledTimes(3);

  // Then the write tries the new endpoint; its success clears the mark, so reads ask it again.
  now += 1;
  mocks.apiJson.mockResolvedValueOnce({ applied: true });
  await writeLiveChatPreset("chat-1", "plan");
  expect(mocks.apiJson.mock.calls.at(-1)?.slice(2)).toEqual(["/v1/chat/permission-preset", { session_id: "chat-1", preset: "plan" }]);
  mocks.apiJson.mockResolvedValueOnce({ preset: "ask", approval_mode: "ask", plan_mode: false });
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toMatchObject({ preset: "ask" });
  mocks.apiJson.mockResolvedValueOnce({ preset: "ask", approval_mode: "ask", plan_mode: false });
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toMatchObject({ preset: "ask" });
  expect(mocks.apiJson).toHaveBeenCalledTimes(6);
});

it("a write's 405 also sets the flag; network errors and 5xx do not", async () => {
  mocks.apiJson.mockRejectedValueOnce(missing(405)).mockResolvedValueOnce({});
  await writeLiveChatPreset("chat-1", "ask");
  mocks.apiJson.mockClear();
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toBeNull();
  expect(mocks.apiJson).not.toHaveBeenCalled();

  resetPresetEndpointMemory();
  mocks.apiJson.mockRejectedValueOnce(new Error("offline")).mockRejectedValueOnce(missing(500))
    .mockResolvedValueOnce({ preset: "ask", approval_mode: "ask", plan_mode: false });
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).rejects.toThrow("offline");
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).rejects.toMatchObject({ status: 500 });
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toMatchObject({ preset: "ask" });
  expect(mocks.apiJson).toHaveBeenCalledTimes(3);
});

it("reads the gateway's preset, the mode under plan mode, and nothing from a broken body", () => {
  expect(parseChatPermissionPreset({ session_id: "chat-1", preset: "plan", approval_mode: "full_auto", plan_mode: true }))
    .toEqual({ preset: "plan", approvalMode: "full_auto", planMode: true });
  expect(parseChatPermissionPreset({ session_id: "chat-1", preset: "auto_risky", approval_mode: "auto_risky", plan_mode: false }))
    .toEqual({ preset: "auto_risky", approvalMode: "auto_risky", planMode: false });
  expect(parseChatPermissionPreset({ session_id: "chat-1", preset: "", plan_mode: false }))
    .toEqual({ preset: "", approvalMode: null, planMode: false });
  // plan_mode wins over a preset that says otherwise; unknown ids are no answer.
  expect(parseChatPermissionPreset({ preset: "ask", plan_mode: true })).toEqual({ preset: "plan", approvalMode: "ask", planMode: true });
  expect(parseChatPermissionPreset({ preset: "Plan", plan_mode: false })).toBeNull();
  expect(parseChatPermissionPreset([])).toBeNull();
  expect(parseChatPermissionPreset(null)).toBeNull();
});

it("reads by gateway session or provider session, and an old gateway's 404 is no answer", async () => {
  mocks.apiJson.mockResolvedValueOnce({ session_id: "chat-1", preset: "ask", approval_mode: "ask", plan_mode: false });
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).resolves.toEqual({ preset: "ask", approvalMode: "ask", planMode: false });
  expect(mocks.apiJson).toHaveBeenLastCalledWith("gateway", "GET", "/v1/chat/permission-preset?session_id=chat-1");
  mocks.apiJson.mockRejectedValueOnce(missing(404));
  await expect(readChatPermissionPreset({ cliSessionId: "provider/7" })).resolves.toBeNull();
  expect(mocks.apiJson).toHaveBeenLastCalledWith("gateway", "GET", "/v1/chat/permission-preset?cli_session_id=provider%2F7");
  resetPresetEndpointMemory();
  mocks.apiJson.mockRejectedValueOnce(new Error("offline"));
  await expect(readChatPermissionPreset({ sessionId: "chat-1" })).rejects.toThrow("offline");
});

it("writes the preset, and falls back to the approval-mode endpoint on a gateway that does not know it", async () => {
  mocks.apiJson.mockResolvedValueOnce({ applied: true });
  await writeLiveChatPreset("chat-1", "full_auto");
  expect(mocks.apiJson.mock.calls).toEqual([["gateway", "POST", "/v1/chat/permission-preset", { session_id: "chat-1", preset: "full_auto" }]]);

  for (const status of [404, 405]) {
    resetPresetEndpointMemory();
    mocks.apiJson.mockReset().mockRejectedValueOnce(missing(status)).mockResolvedValueOnce({});
    await writeLiveChatPreset("chat-1", "ask");
    expect(mocks.apiJson.mock.calls.map((call) => [call[2], call[3]])).toEqual([
      ["/v1/chat/permission-preset", { session_id: "chat-1", preset: "ask" }],
      ["/v1/chat/approval-mode", { session_id: "chat-1", mode: "ask" }],
    ]);
  }
  // Plan has no older endpoint: the old gateway's plan mode is the turn's own flag.
  resetPresetEndpointMemory();
  mocks.apiJson.mockReset().mockRejectedValueOnce(missing(404));
  await writeLiveChatPreset("chat-1", "plan");
  expect(mocks.apiJson).toHaveBeenCalledOnce();
  // Any other failure is the caller's to show.
  mocks.apiJson.mockReset().mockRejectedValueOnce(missing(500));
  await expect(writeLiveChatPreset("chat-1", "ask")).rejects.toMatchObject({ status: 500 });
});
