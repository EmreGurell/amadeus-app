import { act } from "react";
import { createRoot } from "react-dom/client";
import { useVoiceDictationSupported } from "@/hooks/use-voice-dictation-support";
const mocks = vi.hoisted(() => ({ invoke: vi.fn().mockResolvedValue(true) }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
it("does not probe native voice permissions in chat-only child windows", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 Object.defineProperty(window, "__TAURI_INTERNALS__", { value: {}, configurable: true });
 const node = document.createElement("div"); const root = createRoot(node);
 function Probe({ enabled }: { enabled: boolean }) { return <span>{String(useVoiceDictationSupported(enabled))}</span>; }
 try {
  mocks.invoke.mockClear();
  await act(async () => root.render(<Probe enabled={false} />));
  expect(node.textContent).toBe("false"); expect(mocks.invoke).not.toHaveBeenCalled();
  await act(async () => root.render(<Probe enabled />));
  expect(node.textContent).toBe("true"); expect(mocks.invoke).toHaveBeenCalledWith("voice_dictation_supported");
  await act(async () => root.render(<Probe enabled={false} />));
  expect(node.textContent).toBe("false"); expect(mocks.invoke).toHaveBeenCalledOnce();
 } finally { await act(async () => root.unmount()); delete (window as any).__TAURI_INTERNALS__; }
});
