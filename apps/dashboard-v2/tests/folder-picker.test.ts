import { open } from "@tauri-apps/plugin-dialog";
import { pickFolder } from "@/lib/folder-picker";

vi.mock("@tauri-apps/plugin-dialog", () => ({ open: vi.fn() }));

const mockedOpen = vi.mocked(open);

beforeEach(() => mockedOpen.mockReset());

describe("pickFolder", () => {
  it("opens one directory from the supplied default path", async () => {
    mockedOpen.mockResolvedValue("/home/test/Documents/source");

    await expect(pickFolder("/home/test/Documents")).resolves.toBe("/home/test/Documents/source");
    expect(mockedOpen).toHaveBeenCalledWith({
      directory: true,
      multiple: false,
      defaultPath: "/home/test/Documents",
    });
  });

  it("returns null when the dialog is cancelled", async () => {
    mockedOpen.mockResolvedValue(null);

    await expect(pickFolder()).resolves.toBeNull();
    expect(mockedOpen).toHaveBeenCalledWith({ directory: true, multiple: false });
  });
});
