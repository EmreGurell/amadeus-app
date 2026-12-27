import { projectChatsFor } from "@/lib/project-chats";
import type { ChatSession } from "@/lib/api";

const row = (id: number, title: string, created_at: string, chat_project_id: number | null): ChatSession => ({
  id, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null, project_id: null,
  adhoc_workdir: null, cli_session_id: `c${id}`, title, created_at, parent_session_id: null, chat_project_id,
});
const sessions = [
  row(1, "Eski hata", "2026-10-01T10:00:00Z", 7),
  row(2, "Yeni ÖZELLİK", "2026-10-03T10:00:00Z", 7),
  row(3, "Başka proje", "2026-10-04T10:00:00Z", 8),
  row(4, "Projesiz", "2026-10-05T10:00:00Z", null),
];

describe("projectChatsFor", () => {
  it("yalnız projenin sohbetlerini en yeni önce döndürür", () => {
    expect(projectChatsFor(sessions, 7).map((s) => s.id)).toEqual([2, 1]);
  });
  it("başlıkta büyük/küçük harf ve Türkçe karaktere duyarsız süzer", () => {
    expect(projectChatsFor(sessions, 7, " özellik ").map((s) => s.id)).toEqual([2]);
    expect(projectChatsFor(sessions, 7, "yok")).toEqual([]);
  });
  it("girdi dizisini değiştirmez", () => {
    const copy = [...sessions];
    projectChatsFor(sessions, 7);
    expect(sessions).toEqual(copy);
  });
});
