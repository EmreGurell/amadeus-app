import assert from "node:assert/strict";
import { test } from "node:test";
import { isActiveContent, isDirectlyOpenable, isPreviewableImage, safeFileName } from "./file-safety.ts";

const TEXT = "text/plain; charset=utf-8";
const TEXT_EXTENSIONS = ["txt", "md", "markdown", "csv", "tsv", "log", "json", "jsonl", "yaml", "yml", "toml", "ini", "conf", "diff", "patch"];

test("only known passive types are opened directly, whatever the case of the name or the type", () => {
  for (const extension of TEXT_EXTENSIONS) {
    assert.equal(isDirectlyOpenable(`rapor.${extension}`, TEXT), true, extension);
    assert.equal(isDirectlyOpenable(`RAPOR.${extension.toUpperCase()}`, "TEXT/PLAIN"), true, extension);
  }
  for (const [extension, mime] of [["png", "image/png"], ["jpg", "image/jpeg"], ["jpeg", "image/jpeg"], ["webp", "image/webp"],
    ["gif", "image/gif"], ["pdf", "application/pdf"], ["mp3", "audio/mpeg"], ["m4a", "audio/mp4"], ["mp4", "video/mp4"],
    ["mov", "video/quicktime"]] as const) {
    assert.equal(isDirectlyOpenable(`rapor.${extension}`, mime), true, extension);
    assert.equal(isDirectlyOpenable(`RAPOR.${extension.toUpperCase()}`, mime.toUpperCase()), true, extension);
  }
  for (const name of ["a.b.pdf.txt", "fatura\u{202E}.txt", "klasör/notlar.md", "..gizli.log", "app.config.json"]) {
    assert.equal(isDirectlyOpenable(name, TEXT), true, JSON.stringify(name));
  }
});

test("source code, unknown types and names without an extension are not opened", () => {
  for (const name of ["a.py", "a.ts", "a.tsx", "a.jsx", "a.cjs", "a.go", "a.rs", "a.swift", "a.css", "a.sql", "a.docx", "a.zip", "a.tiff",
    "Makefile", "txt", "pdf", ".env", ".txt", "rapor.", "rapor.txt.", "rapor.txt .bak", "", "dosya"]) {
    assert.equal(isDirectlyOpenable(name, TEXT), false, JSON.stringify(name));
  }
});

test("an active extension in any part of the name keeps a file from being opened", () => {
  for (const name of ["a.sh.txt", "kur.command.md", "a.PY.log", "a.js .json", "my.app.log", "rapor.html.txt", "sayfa.html (1).txt",
    "a.\u{17F}h.txt", "a.terminal..txt"]) assert.equal(isDirectlyOpenable(name, TEXT), false, JSON.stringify(name));
});

test("a type that does not fit the extension keeps a file from being opened", () => {
  for (const [name, mime] of [["a.png", TEXT], ["a.png", "application/pdf"], ["a.png", "image/svg+xml"], ["a.pdf", TEXT],
    ["a.pdf", "image/png"], ["a.txt", "application/pdf"], ["a.txt", "image/png"], ["a.txt", "application/octet-stream"], ["a.txt", "text/html"],
    ["a.txt", "text/xml"], ["a.txt", ""], ["a.pdf", undefined]] as const) {
    assert.equal(isDirectlyOpenable(name, mime), false, `${name} ${mime}`);
  }
  for (const value of [undefined, null, 5, {}]) assert.equal(isDirectlyOpenable(value, value), false);
});

test("every type that can run a script is active content by its name, as the gateway stores them all as plain text", () => {
  for (const extension of ["html", "htm", "xhtml", "xht", "svg", "svgz", "xml", "xsl", "xslt", "js", "mjs", "command", "sh", "app",
    "scpt", "jar", "py", "rb", "pl", "php", "bat", "cmd", "ps1", "vbs", "webloc", "url", "terminal", "workflow", "action"]) {
    assert.equal(isActiveContent(`rapor.${extension}`, TEXT), true, extension);
    assert.equal(isActiveContent(`RAPOR.${extension.toUpperCase()}`, TEXT), true, extension);
  }
});

test("a name that hides its type is still active content", () => {
  for (const name of ["rapor.html.", "rapor.html . .", "rapor.sh ", "rapor.ht\u{200B}ml", "rapor\u{202E}fdp.sh", "rapor.pdf.sh", ".html",
    "klasör/rapor.command", "klasör\\rapor.command", "rapor..sh", "rapor.\u{17F}h",
    // .html and .svg anywhere in the name, not only at its end.
    "rapor.html.txt", "logo.SVG.png", "sayfa.html (1).txt"]) assert.equal(isActiveContent(name, TEXT), true, JSON.stringify(name));
});

test("a markup type is active content whatever the name", () => {
  for (const mime of ["text/html", "TEXT/HTML; charset=utf-8", "image/svg+xml", "application/xhtml+xml", "application/rss+xml ; a=b",
    "text/xml", "application/xml"]) assert.equal(isActiveContent("rapor.txt", mime), true, mime);
});

test("ordinary files are not active content", () => {
  for (const name of ["rapor.pdf", "grafik.png", "notlar.md", "veri.json", "sh.txt", "html", "svg notları.txt", "xml", "Makefile", ".env", ""]) {
    assert.equal(isActiveContent(name, TEXT), false, name);
  }
  assert.equal(isActiveContent("rapor.pdf", "application/pdf"), false);
  for (const value of [undefined, null, 5, {}]) assert.equal(isActiveContent(value, value), false);
});

test("only png, jpg, webp and gif are previewed", () => {
  for (const mime of ["image/png", "image/jpeg", "image/webp", "image/gif", "IMAGE/PNG"]) assert.equal(isPreviewableImage("a.png", mime), true, mime);
  for (const mime of ["image/svg+xml", "image/tiff", "image/heic", "application/pdf", TEXT, "", undefined]) {
    assert.equal(isPreviewableImage("a.png", mime), false, String(mime));
  }
  assert.equal(isPreviewableImage("logo.svg", "image/png"), false);
  assert.equal(isPreviewableImage("logo.svg.png", "image/png"), false);
});

test("safeFileName leaves a name without a path", () => {
  for (const [name, safe] of [["rapor.pdf", "rapor.pdf"], ["Ğüşıöç İ 🚀.txt", "Ğüşıöç İ 🚀.txt"], [".env", ".env"],
    ["../../.ssh/config", "config"], ["..\\..\\a.txt", "a.txt"], ["/etc/hosts", "hosts"], ["klasör/a.pdf/", "a.pdf"], ["a.pdf/..", "a.pdf"],
    ["..gizli", ".gizli"], ["rapor...pdf", "rapor.pdf"], [".\u{200B}./a.txt", "a.txt"], ["a\u0000/b\u{202E}.txt", "b.txt"]] as const) {
    assert.equal(safeFileName(name), safe, JSON.stringify(name));
  }
  for (const value of ["", ".", "..", "...", "../", "/", "\\", ". .", "\u{202E}", undefined, 5]) assert.equal(safeFileName(value), "dosya", JSON.stringify(value));
});
