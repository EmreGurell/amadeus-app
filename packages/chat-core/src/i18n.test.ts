import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { locale, setCatalog, t, tServer, tServerBody } from "./i18n.ts";

afterEach(() => setCatalog(null, "tr-TR"));

test("a text is its own Turkish and fills its values", () => {
  assert.equal(t("Kaydet"), "Kaydet");
  assert.equal(t("{ad} silindi, {n} kaldı", { ad: "$& Rapor", n: 0 }), "$& Rapor silindi, 0 kaldı");
  assert.equal(t("{var} ve {yok}", { var: "bir" }), "bir ve {yok}");
  assert.equal(t("Son{ek}", { ek: false }), "Son");
  assert.equal(locale(), "tr-TR");
});

test("the catalog answers, and what it lacks stays as written", () => {
  setCatalog({ "{n} dosya": "{n} files", Kaydet: "Save" }, "en-US");
  assert.equal(t("{n} dosya", { n: 3 }), "3 files");
  assert.equal(t("Vazgeç"), "Vazgeç");
  setCatalog({ "{n} dosya": "{n} {n:file|files}" }, "en-US");
  assert.equal(t("{n} dosya", { n: 1 }), "1 file");
  assert.equal(t("{n} dosya", { n: 0 }), "0 files");
  setCatalog({ "{n} dosya": "{n} files", Kaydet: "Save" }, "en-US");
  assert.equal(t("toString"), "toString");
  assert.equal(tServer("Kaydet"), "Save");
  assert.equal(locale(), "en-US");
});

test("a service's text is known whole or by its first part, and its codes are left alone", () => {
  setCatalog({ "Not bulunamadı": "Note not found", "Dosya açılamadı: {error}": "The file could not be opened: {error}" }, "en-US");
  assert.equal(tServer("Dosya açılamadı: /a: izin yok"), "The file could not be opened: /a: izin yok");
  assert.equal(tServer("Başka: Not bulunamadı"), "Başka: Not bulunamadı");
  assert.equal(tServerBody('{"error":"not_found","message":"Not bulunamadı"}'), '{"error":"not_found","message":"Note not found"}');
  assert.equal(tServerBody('{"message":["Not bulunamadı","x"]}'), '{"message":["Note not found","x"]}');
  assert.equal(tServerBody("{bozuk"), "{bozuk");
  assert.equal(tServerBody("Not bulunamadı"), "Note not found");
});
