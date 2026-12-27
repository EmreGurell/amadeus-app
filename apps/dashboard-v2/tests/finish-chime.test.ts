import { describe, expect, it, vi } from "vitest";
import { createChimeGate, findFinishedSessions, readFinishSoundEnabled, writeFinishSoundEnabled } from "@/lib/finish-chime";

describe("findFinishedSessions", () => {
  it("önceki durum bilinmiyorsa bitiş saymaz", () => {
    expect(findFinishedSessions(null, new Set())).toEqual([]);
  });
  it("çalışırken kaybolan oturumları bitmiş sayar", () => {
    expect(findFinishedSessions(new Set([1, 2, 3]), new Set([2]))).toEqual([1, 3]);
  });
  it("yeni başlayan oturum bitiş değildir", () => {
    expect(findFinishedSessions(new Set([1]), new Set([1, 2]))).toEqual([]);
  });
});

describe("createChimeGate", () => {
  it("1.5 sn içinde ikinci sesi engeller", () => {
    const gate = createChimeGate(1500);
    expect(gate(2, 10_000)).toBe(true);
    expect(gate(1, 11_000)).toBe(false);
    expect(gate(1, 11_500)).toBe(true);
  });
  it("bitiş yoksa çalmaz ve süreyi başlatmaz", () => {
    const gate = createChimeGate(1500);
    expect(gate(0, 0)).toBe(false);
    expect(gate(1, 1)).toBe(true);
  });
});

describe("finish sound preference", () => {
  it("varsayılan açık, kapatılınca kalıcı", () => {
    window.localStorage.clear();
    expect(readFinishSoundEnabled()).toBe(true);
    writeFinishSoundEnabled(false);
    expect(readFinishSoundEnabled()).toBe(false);
    writeFinishSoundEnabled(true);
    expect(readFinishSoundEnabled()).toBe(true);
  });
});

describe("watchFinishedChats", () => {
  it("çalışıyor->bitti geçişinde bir kez çalar, ilk durumda çalmaz", async () => {
    window.localStorage.clear();
    const runtime = await import("@/lib/chat-session-runtime");
    const { watchFinishedChats } = await import("@/lib/finish-chime");
    const owner = {};
    const play = vi.fn();
    runtime.setChatSessionStream(7, owner, true);
    const stop = watchFinishedChats(play, () => 5_000);
    expect(play).not.toHaveBeenCalled();
    runtime.setChatSessionStream(7, owner, false);
    expect(play).toHaveBeenCalledTimes(1);
    stop();
  });
});
