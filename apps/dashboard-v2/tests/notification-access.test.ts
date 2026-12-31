import { onNotificationOpensChat } from "@/lib/notification-access";

const mocks = vi.hoisted(() => ({ take: vi.fn(), listen: vi.fn() }));
vi.mock("@/lib/desktop-bridge", () => ({ takeNotificationChat: mocks.take, notificationAccess: vi.fn() }));
vi.mock("@tauri-apps/api/event", () => ({ listen: mocks.listen }));

it("opens the chat of a click that came before anything listened, and of each later one", async () => {
  Object.defineProperty(window, "__TAURI_INTERNALS__", { value: {}, configurable: true });
  const unlisten = vi.fn();
  let click!: () => void;
  mocks.listen.mockImplementation(async (_name: string, handler: () => void) => { click = handler; return unlisten; });
  mocks.take.mockResolvedValueOnce(5).mockResolvedValueOnce(8).mockResolvedValue(null);
  const open = vi.fn();
  const stop = onNotificationOpensChat(open);
  await vi.waitFor(() => expect(open.mock.calls).toEqual([[5]]));
  click();
  await vi.waitFor(() => expect(open.mock.calls).toEqual([[5], [8]]));
  stop();
  expect(unlisten).toHaveBeenCalledTimes(1);
  Reflect.deleteProperty(window, "__TAURI_INTERNALS__");
});
