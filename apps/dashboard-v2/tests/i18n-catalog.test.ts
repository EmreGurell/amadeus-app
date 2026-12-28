import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import { afterEach, describe, expect, it } from "vitest";
import app from "@/locales/en-app";
import services from "@/locales/en-services";
import { chooseLanguage, language, setLanguage, LANGUAGE_KEY } from "@/lib/i18n";
import { locale, t } from "@amadeus/chat-core/i18n";

const root = path.resolve(__dirname, "../src"), core = path.resolve(__dirname, "../../../packages/chat-core/src");
const sources = [root, core].flatMap((base) => (fs.readdirSync(base, { recursive: true }) as string[]).map((name) => path.join(base, name)))
  .filter((name) => /\.(tsx?|mjs)$/.test(name) && !/\.test\.|\.d\.ts$|[\\/]locales[\\/]|[\\/]i18n\.ts$|browser-spike/.test(name));
const TURKISH = /[çğıöşüÇĞİÖŞÜ]/;
// Turkish on purpose: told to the model, read back from stored or served text, or spoken as a Turkish sample.
// The window at the start has both languages in itself.
const KEPT = [/chat-session-context\.mjs$/, /voice-settings\.mjs$/, /splash[\\/]splash\.ts$/];
const KEPT_TEXT = /^(verification_pending: |Kullanım limiti nedeniyle yarıda kaldı|Aşağıdaki metin zamanlanmış|\n\[… kısaltıldı|Yanıt akışı durduruldu\.$|ödeme gerekli$|hız sınırı$|Hesap değişti|cancelled: |önerilen$|(backend|gateway|Gateway|ollama)'e ulaşılamadı$|İstek zaman aşımına uğradı$|Fast mod uygulanmadı: |\n\(anlam araması|\[\.\.\. |\n… \(kısaltıldı|… \(kısaltıldı|Çalışan (bot|ajan) var:$|Yardımcı botlardan gelen mesajlar:|\n\nBunları değerlendirip)/;

const used = new Set<string>(), bare: string[] = [];
for (const file of sources) {
  const text = fs.readFileSync(file, "utf8");
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true, file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const visit = (node: ts.Node): void => {
    if (ts.isImportDeclaration(node) || ts.isTypeNode(node)) return;
    if (ts.isCallExpression(node)) {
      const name = node.expression.getText(source), first = node.arguments[0];
      if (/^console\./.test(name)) return;
      if (/^(t|tr|tKey|tServer)$/.test(name) && first && ts.isStringLiteralLike(first)) {
        used.add(first.text); node.arguments.slice(1).forEach(visit); return;
      }
    }
    const literal = ts.isStringLiteralLike(node) || ts.isJsxText(node) ? node.text
      : ts.isTemplateExpression(node) ? [node.head.text, ...node.templateSpans.map((span) => span.literal.text)].find((part) => TURKISH.test(part)) : undefined;
    if (literal && literal.trim().length > 1 && TURKISH.test(literal) && !KEPT_TEXT.test(literal) && !KEPT.some((one) => one.test(file))) {
      bare.push(`${path.relative(root, file)}:${source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1} ${literal.trim().slice(0, 80)}`);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}
// "{n:file|files}" repeats a value to choose a word; it counts as that value.
const names = (text: string) => [...new Set([...text.matchAll(/\{(\w+)(?::[^{}|]*\|[^{}|]*)?\}/g)].map((match) => match[1]))].sort();

describe("the English catalog", () => {
  it("has every text the app shows, and nothing it no longer uses", () => {
    expect([...used].filter((key) => !Object.hasOwn(app, key))).toEqual([]);
    expect(Object.keys(app).filter((key) => !used.has(key))).toEqual([]);
  });

  it("keeps the values and the edges of a text", () => {
    const wrong = Object.entries({ ...services, ...app }).filter(([key, text]) => names(key).join() !== names(text).join()
      || /^\s/.test(key) !== /^\s/.test(text) || /\s$/.test(key) !== /\s$/.test(text) || text.trim() === "");
    expect(wrong).toEqual([]);
  });

  it("leaves no Turkish text outside t()", () => { expect(bare).toEqual([]); });
});

describe("the language", () => {
  afterEach(() => { setLanguage("tr", null); localStorage.clear(); });

  it("follows the system on a new install and stays Turkish on one that was used before", () => {
    expect(chooseLanguage(localStorage, "de-DE")).toBe("en");
    expect(chooseLanguage(localStorage, "tr-TR")).toBe("en"); // the first choice was kept
    localStorage.clear();
    expect(chooseLanguage(localStorage, "tr")).toBe("tr");
    localStorage.clear();
    localStorage.setItem("amadeus.v2.sidebar", "1");
    expect(chooseLanguage(localStorage, "en-US")).toBe("tr");
    expect(localStorage.getItem(LANGUAGE_KEY)).toBe("tr");
  });

  it("answers from the catalog with that language's number and date form", () => {
    setLanguage("en", app);
    expect(language()).toBe("en");
    expect(locale()).toBe("en-US");
    expect(t("Kaydet")).toBe("Save");
  });
});
