import { useEffect, useRef, useState } from "react";
import { ChevronRight } from "@/components/icons";
import { apiJson, type ChatProject } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { t } from "@amadeus/chat-core/i18n";

export function ProjectRecipeExport({ repoId, open, onOpenChange }: { repoId: number; open: boolean; onOpenChange: (open: boolean) => void }) {
  const [includeUrl, setIncludeUrl] = useState(false);
  const [includeInstructions, setIncludeInstructions] = useState(false);
  const [preview, setPreview] = useState("");
  const [error, setError] = useState("");
  useEffect(() => {
    if (!open) { setIncludeUrl(false); setIncludeInstructions(false); setPreview(""); setError(""); return; }
    let current = true;
    setPreview(""); setError("");
    const query = new URLSearchParams({ include_url: String(includeUrl), include_instructions: String(includeInstructions) });
    apiJson<unknown>("backend", "GET", `/projects/${repoId}/recipe?${query}`).then((value) => {
      if (current) setPreview(JSON.stringify(value, null, 2));
    }).catch(() => { if (current) setError(t("Tarif hazırlanamadı. GitHub adresini veya proje ayarlarını kontrol et.")); });
    return () => { current = false; };
  }, [repoId, open, includeUrl, includeInstructions]);
  const download = () => {
    const url = URL.createObjectURL(new Blob([preview + "\n"], { type: "application/json" }));
    const link = document.createElement("a"); link.href = url; link.download = "amadeus-project.json"; document.body.append(link); link.click(); link.remove(); window.setTimeout(() => URL.revokeObjectURL(url), 0);
  };
  return <Dialog open={open} onOpenChange={onOpenChange}><DialogContent>
    <DialogHeader><DialogTitle>{t("Proje tarifini dışa aktar")}</DialogTitle><DialogDescription>{t("Tarifi kaydetmeden önce içeriğini gözden geçir. Yerel yollar, sohbetler ve kaynaklar eklenmez.")}</DialogDescription></DialogHeader>
    <label className="flex items-center gap-2 text-[13px]"><input type="checkbox" checked={includeUrl} onChange={(e) => setIncludeUrl(e.target.checked)} />{t("GitHub adresini ekle")}</label>
    <label className="flex items-center gap-2 text-[13px]"><input type="checkbox" checked={includeInstructions} onChange={(e) => setIncludeInstructions(e.target.checked)} />{t("Proje talimatlarını ekle (gizli bilgi içermediğini kontrol et)")}</label>
    <Textarea aria-label={t("Tarif önizlemesi")} readOnly rows={12} value={preview} />
    {error && <p role="alert" className="text-error text-sm">{error}</p>}
    <DialogFooter><Button disabled={!preview} onClick={download}>{t("Dosyayı indir")}</Button></DialogFooter>
  </DialogContent></Dialog>;
}

export function ProjectRecipeImport({ repoPath, validRepoPath, onCreated }: { repoPath: string; validRepoPath: boolean; onCreated: (project: ChatProject) => void }) {
  const [raw, setRaw] = useState("");
  const [githubUrl, setGithubUrl] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [fileName, setFileName] = useState("");
  const fileInput = useRef<HTMLInputElement>(null);
  const run = async () => {
    let recipe: unknown;
    try { recipe = JSON.parse(raw); } catch { setError(t("Bu geçerli bir tarif değil.")); return; }
    setError(""); setBusy(true);
    try {
      const recipeName = typeof recipe === "object" && recipe !== null && "name" in recipe && typeof recipe.name === "string" ? recipe.name : "Imported";
      const result = await apiJson<{ chat: ChatProject }>("backend", "POST", "/projects/recipe/import", { recipe, repo_path: repoPath, vault_note: recipeName, ...(githubUrl.trim() ? { github_url: githubUrl.trim() } : {}) });
      onCreated(result.chat);
    } catch { setError(t("Tariften kurulamadı. Klasörü ve GitHub adresini kontrol et.")); }
    finally { setBusy(false); }
  };
  const read = (file: File | undefined) => {
    if (!file) return;
    if (file.size > 65536) { setError(t("Tarif dosyası çok büyük.")); return; }
    setError("");
    void file.text().then((text) => { setRaw(text); setFileName(file.name); }).catch(() => setError(t("Tarif dosyası okunamadı.")));
  };
  return <details className="group mt-10 border-t border-[var(--customize-border)] pt-4">
    <summary className="flex cursor-pointer list-none items-center gap-1.5 rounded-md text-[13px] font-medium text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 [&::-webkit-details-marker]:hidden">
      <ChevronRight aria-hidden="true" className="size-3.5 text-muted-foreground transition-transform group-open:rotate-90" />{t("Tarif dosyasından kur")}
    </summary>
    <div className="mt-2 flex flex-col gap-3 pl-5">
      <p className="text-[12px] leading-[18px] text-muted-foreground">{t("Başka birinin dışa aktardığı proje ayarlarını kullanır. Önce yukarıdan klasörü seç, sonra tarif dosyasını ver ya da içeriğini yapıştır.")}</p>
      <input aria-label={t("Tarif dosyası")} accept="application/json,.json" className="hidden" onChange={(event) => { read(event.target.files?.[0]); event.target.value = ""; }} ref={fileInput} type="file" />
      <div className="flex min-w-0 items-center gap-3">
        <Button className="h-8 rounded-lg border-[var(--customize-border)] px-3 text-[12px]" onClick={() => fileInput.current?.click()} type="button" variant="outline">{t("Dosya seç")}</Button>
        {fileName && <span className="min-w-0 truncate text-[12px] text-muted-foreground">{fileName}</span>}
      </div>
      <Textarea aria-label={t("Proje tarifi")} className="font-mono text-[12px]" onChange={(event) => { setRaw(event.target.value); setFileName(""); }} placeholder={t("Tarifin içeriği")} rows={5} value={raw} />
      <label className="flex flex-col gap-1.5 text-[12px] text-foreground">{t("GitHub adresi (isteğe bağlı)")}
        <Input className="h-9 border-[var(--customize-border)] bg-transparent text-[13px]" onChange={(event) => setGithubUrl(event.target.value)} placeholder="https://github.com/…" value={githubUrl} />
        <span className="text-muted-foreground">{t("Yalnız tarif bir dal adı içeriyor ama adres içermiyorsa gerekir.")}</span>
      </label>
      {error && <p className="text-[12px] text-error" role="alert">{error}</p>}
      <Button className="h-8 self-start rounded-lg px-4 text-[12px]" disabled={busy || !raw || !validRepoPath} onClick={() => void run()} type="button">{t("Tariften kur")}</Button>
    </div>
  </details>;
}
