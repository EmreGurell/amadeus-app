import app from "@/locales/en-app";
import services from "@/locales/en-services";
import { setLanguage } from "@/lib/i18n";

// In English, too, the app must know the sentences the services write in Turkish, and store its own as written.
const load = async () => {
  vi.resetModules();
  const i18n = await import("@/lib/i18n");
  i18n.setLanguage("en", { ...services, ...app });
};
afterEach(() => { setLanguage("tr", null); vi.resetModules(); });

describe("an English app reading Turkish answers", () => {
  it("knows a cancelled and a waiting automation run", async () => {
    await load();
    const { automationTaskErrorLabel, classifyAutomationRun } = await import("@/components/app/automations/automation-run-stats");
    const cancelled = "cancelled: Kullanıcı tarafından çalıştırılmadan iptal edildi";
    expect(classifyAutomationRun({ outcome: "created", detail: null, task_status: "error", task_error: cancelled })).toBe("neutral");
    expect(automationTaskErrorLabel("verification_pending: Sonuç bağımsız inceleme bekliyor")).toBe(app["İnceleme bekliyor"]);
  });

  it("knows a sub-agent's result, a recommended option and the search tools' own lines", async () => {
    await load();
    const { roomResultMarkdown } = await import("@/lib/room-result-message");
    expect(roomResultMarkdown('Sonuç verildi\n{"a":1}')).toBe(`${app["Sonuç verildi"]}\n\n\`\`\`json\n{"a":1}\n\`\`\``);
    const { stripRecommendationMark } = await import("@/lib/question-recommendation");
    expect(stripRecommendationMark("Kısa yol (Önerilen)")).toBe("Kısa yol");
    expect(stripRecommendationMark("Short way (Recommended)")).toBe("Short way");
  });

  it("says who is still working when a group cannot be deleted", async () => {
    await load();
    const { ApiError } = await import("@/lib/api");
    const { groupDeleteErrorMessage } = await import("@/components/app/group-delete-flow");
    expect(groupDeleteErrorMessage(new ApiError(409, JSON.stringify({ error: "Çalışan bot var: Hera" })))).toBe("Hera is still working; wait for it to finish");
  });

  it("stores its notices as written and shows them in English", async () => {
    await load();
    const { emptyTranscript, shownNoticeText, toWire, transcriptReducer } = await import("@/lib/transcript");
    const state = transcriptReducer(emptyTranscript, { type: "event", id: "s", event: { type: "user_stopped" } });
    expect(toWire(state.items).at(-1)?.text).toBe("Durduruldu");
    expect(shownNoticeText("Durduruldu")).toBe("Stopped");
    expect(shownNoticeText("Plan moduna geçildi: önce bakacağım")).toBe("Switched to plan mode: önce bakacağım");
    expect(shownNoticeText("Hesap değişti: a → b (kota doldu)")).toMatch(/^Account (changed|switched) \((?!kota)/);
    expect(shownNoticeText("Zamanlanmış uyandırma: rapora bak")).toBe("Scheduled wake-up: rapora bak");
    const { ApiError } = await import("@/lib/api");
    const { describeError } = await import("@/lib/error-summary");
    const stored = describeError(new ApiError(0, "gateway'e ulaşılamadı: http://127.0.0.1/x"));
    expect(stored).toBe("Amadeus servisine ulaşılamadı");
    expect(shownNoticeText(stored)).toBe("Couldn't reach the Amadeus service");
    expect(shownNoticeText(`HTTP 503: ${stored}`)).toBe("HTTP 503: Couldn't reach the Amadeus service");
    expect(shownNoticeText("a model's own words")).toBe("a model's own words");
  });
});
