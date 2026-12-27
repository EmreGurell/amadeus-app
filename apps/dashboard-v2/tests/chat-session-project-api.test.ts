const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));

vi.mock("@tauri-apps/api/core", () => ({
  Channel: class {},
  invoke: mocks.invoke,
}));

import { updateChatSessionChatProject } from "@/lib/api";

describe("chat session project updates", () => {
  beforeEach(() => {
    mocks.invoke.mockReset();
    mocks.invoke.mockResolvedValue({ status: 204, body: "" });
  });

  it.each([7, null])("PATCHes chat_project_id as %s", async (chatProjectId) => {
    await updateChatSessionChatProject(12, chatProjectId);

    expect(mocks.invoke).toHaveBeenCalledWith("api_request", {
      service: "backend",
      method: "PATCH",
      path: "/chat/sessions/12",
      body: { chat_project_id: chatProjectId },
    });
  });
});
