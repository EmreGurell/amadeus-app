import { act } from "react";
import { createRoot } from "react-dom/client";
import { DictationFooter } from "@/components/app/dictation-footer";
const mocks = vi.hoisted(() => ({ state: { active: false, pending: false, finishing: false, transcribing: false, installing: false,
 levels: [] as number[], error: null, warning: null, fallbackNotice: null, finish: vi.fn(), cancel: vi.fn(), start: vi.fn(), claimFinishedSessionForSend: vi.fn() } }));
vi.mock("@/hooks/use-dictation", () => ({ useDictation: () => mocks.state }));
vi.mock("@/hooks/use-voice-dictation-support", () => ({ useVoiceDictationSupported: () => true }));
it.each([true, false])("ends capture in an unfocused pane while preserving its draft (active=$0)", async (active) => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 mocks.state.active = active; mocks.state.pending = !active;
 mocks.state.finish.mockReset().mockResolvedValue(null); mocks.state.cancel.mockReset().mockResolvedValue(undefined);
 const node = document.createElement("div"); document.body.append(node); const root = createRoot(node);
 try {
  await act(async () => root.render(<DictationFooter focused={false} text="Existing draft" onTextChange={() => {}} disabled sendDisabled scopeKey="draft:focus" onDictationStateChange={() => {}} footerClassName="" onSend={() => {}}>{() => null}</DictationFooter>));
  if (active) { expect(mocks.state.finish).toHaveBeenCalledOnce(); expect(mocks.state.cancel).not.toHaveBeenCalled(); }
  else { expect(mocks.state.cancel).toHaveBeenCalledOnce(); expect(mocks.state.finish).not.toHaveBeenCalled(); }
 } finally { await act(async () => root.unmount()); node.remove(); mocks.state.active = false; mocks.state.pending = false; }
});
