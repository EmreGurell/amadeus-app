import { mailApproval } from "@/lib/mail-approval";
import { toolActivity } from "@/lib/tool-activity";
import type { TranscriptItem } from "@/lib/transcript";

const ext = (tool: string) => `ext_${"0a".repeat(12)}_${tool}`;
const label = (tool: string) => toolActivity({ kind: "tool", tool } as unknown as TranscriptItem).label;

describe("mailApproval", () => {
  it("shows who gets the reply and its whole text", () => {
    expect(mailApproval(ext("gmail_send_reply"), { message_id: "m1", to: "a@b.example", body: "Merhaba\nyarın uyar" }))
      .toEqual({ title: "Bu yanıt gönderilsin mi?", text: "Kime: a@b.example\n\nMerhaba\nyarın uyar" });
  });

  it("lists every sender and the total to be moved", () => {
    expect(mailApproval(`mcp__amadeus__${ext("gmail_trash_senders")}`, { days: 90, senders: [{ email: "a@x.example", expected_count: 14 }, { email: "b@y.example", expected_count: 9 }] }))
      .toEqual({ title: "23 mail çöp kutusuna taşınsın mı?", text: "a@x.example · 14 mail\nb@y.example · 9 mail" });
    expect(mailApproval(ext("gmail_untrash"), { message_ids: ["a", "b"] })?.title).toBe("2 mail çöp kutusundan geri alınsın mı?");
  });

  it("shows a new mail whole: recipient, subject, attachments, pictures, then the text", () => {
    const input = { to: "hoca@okul.example", subject: "Ödev videosu", body: "Merhaba hocam,\nvideo ekte.", attachments: ["ders videosu.mp4", "rapor.pdf"], inline_images: ["foto.png"] };
    expect(mailApproval(ext("gmail_send_new"), input)).toEqual({
      title: "Bu mail gönderilsin mi?",
      text: "Kime: hoca@okul.example\nKonu: Ödev videosu\nEkler: ders videosu.mp4, rapor.pdf\nMail içindeki görseller: foto.png\n\nMerhaba hocam,\nvideo ekte.",
    });
    expect(mailApproval(`mcp__amadeus__${ext("gmail_send_new")}`, input)?.title).toBe("Bu mail gönderilsin mi?");
    // Without files the lines are left out, not shown empty.
    expect(mailApproval(ext("gmail_send_new"), { to: "a@b.example", subject: "S", body: "B" }))
      .toEqual({ title: "Bu mail gönderilsin mi?", text: "Kime: a@b.example\nKonu: S\n\nB" });
    expect(mailApproval(ext("gmail_send_new"), { to: "a@b.example", subject: "S", body: "B", attachments: [], inline_images: ["x.png"] })?.text)
      .toBe("Kime: a@b.example\nKonu: S\nMail içindeki görseller: x.png\n\nB");
  });

  it("leaves a new mail it cannot show completely to the general card", () => {
    const ok = { to: "a@b.example", subject: "S", body: "B" };
    for (const input of [
      { ...ok, to: ["a@b.example"] },
      { ...ok, subject: undefined },
      { to: ok.to, subject: ok.subject },
      { ...ok, attachments: "a.pdf" },
      { ...ok, attachments: ["a.pdf", 5] },
      { ...ok, inline_images: { 0: "a.png" } },
      { ...ok, cc: "x@y.example" },
      { ...ok, bcc: "x@y.example" },
      null,
      "text",
      ["a"],
    ]) expect(mailApproval(ext("gmail_send_new"), input)).toBeNull();
  });

  it("leaves anything else to the general card", () => {
    expect(mailApproval("gmail_send_reply", { to: "a@b.example", body: "x" })).toBeNull();
    expect(mailApproval(ext("slack_send_reply"), { to: "a", body: "x" })).toBeNull();
    expect(mailApproval(ext("gmail_send_reply"), { to: ["a"], body: "x" })).toBeNull();
    expect(mailApproval(ext("gmail_trash_senders"), { senders: [{ email: "a@x.example", expected_count: 1 }, { email: "b@x.example" }] })).toBeNull();
    expect(mailApproval(undefined, null)).toBeNull();
  });
});

describe("Gmail tool rows", () => {
  // internal/mcpmediation keeps 50 characters of alias: ext_ + 24 hex + _ leaves 21 for the tool name, and the
  // tool's own name is cut only beyond that. The two new tools fit whole, so these exact names are what arrives.
  it("knows the new tools by their whole name, which the alias budget does not cut", () => {
    for (const tool of ["gmail_send_new", "gmail_outbox_files"]) {
      expect(ext(tool).length).toBeLessThanOrEqual(50);
      expect(`mcp__amadeus__${ext(tool)}`.length).toBeLessThanOrEqual(64);
    }
  });

  it("names them in plain words", () => {
    expect(label(ext("gmail_search"))).toBe("Maillerde ara");
    expect(label(`mcp__amadeus__${ext("gmail_unanswer_d42d97")}`)).toBe("Cevapsız göndericileri bul");
    expect(label(ext("gmail_send_reply"))).toBe("Maile yanıt gönder");
    expect(label(ext("gmail_send_new"))).toBe("Yeni mail gönder");
    expect(label(`mcp__amadeus__${ext("gmail_outbox_files")}`)).toBe("Eklenebilecek dosyalara bak");
    expect(label(ext("other_tool"))).toBe("Bağlı aracı kullan");
  });
});
