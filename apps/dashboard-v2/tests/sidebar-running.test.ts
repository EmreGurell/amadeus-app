import { describe, expect, it } from "vitest";
import { countRunningSessions, countSessionActivity, describeSessionActivity, sessionActivity } from "@/lib/sidebar-running";

describe("countRunningSessions", () => {
  it("hiçbiri çalışmıyorsa 0 döner", () => {
    expect(countRunningSessions([1, 2], new Set(), new Map())).toBe(0);
  });
  it("akış ve tur durumunu birlikte sayar, çift saymaz", () => {
    expect(countRunningSessions([1, 2, 3, 4], new Set([1, 2]), new Map([[2, {}], [3, {}]]))).toBe(3);
  });
  it("onay bekleyen oturum çalışan sayılır", () => {
    expect(countRunningSessions([5], new Set(), new Map([[5, { awaitingApproval: true }]]))).toBe(1);
  });
  it("tekrarlı kimlikleri bir kez sayar", () => {
    expect(countRunningSessions([1, 1], new Set([1]), new Map())).toBe(1);
  });
  it("proje dışı oturumları saymaz", () => {
    expect(countRunningSessions([1], new Set([1, 9]), new Map([[8, {}]]))).toBe(1);
  });
});

describe("countSessionActivity", () => {
  it("onay bekleyeni çalışandan ayırır", () => {
    const statuses = new Map([[2, { awaitingApproval: false }], [3, { awaitingApproval: true }]]);
    expect(countSessionActivity([1, 2, 3, 4], new Set([1]), statuses)).toEqual({ working: 2, awaitingApproval: 1 });
  });
  it("tekrarlı ve boşta oturumları saymaz", () => {
    expect(countSessionActivity([1, 1, 5], new Set([1]), new Map())).toEqual({ working: 1, awaitingApproval: 0 });
  });
});

describe("describeSessionActivity", () => {
  it("Türkçe özet üretir", () => {
    expect(describeSessionActivity({ working: 2, awaitingApproval: 1 })).toBe("2 çalışıyor, 1 onay bekliyor");
    expect(describeSessionActivity({ working: 3, awaitingApproval: 0 })).toBe("3 çalışıyor");
    expect(describeSessionActivity({ working: 0, awaitingApproval: 2 })).toBe("2 onay bekliyor");
    expect(describeSessionActivity({ working: 0, awaitingApproval: 0 })).toBe("");
  });
});

describe("sessionActivity", () => {
  it("onay bekleme çalışmadan önce gelir", () => {
    expect(sessionActivity(true, true)).toBe("awaiting");
    expect(sessionActivity(true, false)).toBe("running");
    expect(sessionActivity(false, false)).toBe("idle");
  });
});
