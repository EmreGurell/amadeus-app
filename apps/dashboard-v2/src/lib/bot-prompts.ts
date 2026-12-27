import type { DashboardSkill } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

interface Prompt {
  text: string;
  // Only offered while the bot can reach mail.
  needsMail?: boolean;
}

const CODE_PROMPTS: Prompt[] = [
  { text: t("Şu hatayı bul ve düzelt.") },
  { text: t("Şu özelliği ekle, önce hangi dosyalara dokunacağını söyle.") },
  { text: t("Bu kodu oku, ne yaptığını sade bir dille anlat.") },
  { text: t("Şu fonksiyona bir test yaz.") },
];

const PROMPTS: Record<string, Prompt[]> = {
  amadeus: [
    { text: t("Bugün ne yapmam gerekiyor? Önce önceliklerimi sırala.") },
    { text: t("Şu işi küçük adımlara böl ve her adım için doğru botu öner.") },
    { text: t("Yarım kalan işlerimi topla, hangisinden başlayalım?") },
  ],
  architect: [
    { text: t("Yeni bir özellik eklemeden önce projenin yapısını nasıl planlarsın?") },
    { text: t("Bu iki yaklaşımı karşılaştır, hangisini seçmemi önerirsin?") },
    { text: t("Şu klasörün düzenini oku, neyi daha sade yapabiliriz?") },
  ],
  coder: CODE_PROMPTS,
  reviewer: [
    { text: t("Son yaptığım değişiklikleri oku, hata ya da risk var mı?") },
    { text: t("Bu dosyayı gözden geçir, neyi düzeltmeliyim?") },
    { text: t("Birleştirmeden önce bu değişiklikte nelere bakmalıyım?") },
  ],
  qa: [
    { text: t("Uygulamayı dene, çalışmayan yerleri listele.") },
    { text: t("Şu özellik için neleri test etmeliyim?") },
    { text: t("Kayıt ekranını farklı girişlerle zorla, ne olduğunu raporla.") },
  ],
  devops: [
    { text: t("Yayına almadan önce kontrol etmem gerekenleri sırala.") },
    { text: t("Sunucudaki servislerin durumuna bak.") },
    { text: t("Bu kurulum adımlarını adım adım anlat.") },
  ],
  designer: [
    { text: t("Bu ekranın görünüşünü ve akışını gözden geçir, neyi iyileştirebiliriz?") },
    { text: t("Ayarlar sayfasını daha sade hale getirmek için öneri ver.") },
    { text: t("Bu iki tasarım arasında hangisi daha anlaşılır?") },
  ],
  product: [
    { text: t("Şu fikri net görevlere böl.") },
    { text: t("Elimdeki işler arasında hangisi önce yapılmalı, neden?") },
    { text: t("Bu özellik için kısa bir kabul listesi yaz.") },
  ],
  researcher: [
    { text: t("Şu konuyu araştır ve bulduklarını kaynaklarıyla özetle.") },
    { text: t("Rakiplerin bu konuda ne yaptığına bak.") },
    { text: t("Bu iki seçeneği karşılaştıran kısa bir rapor hazırla.") },
  ],
  librarian: [
    { text: t("Notlarımda şu konuyla ilgili ne yazdığımı bul.") },
    { text: t("Bu notları konulara göre düzenle.") },
    { text: t("Geçen hafta kaydettiğim belgeleri özetle.") },
  ],
  marketer: [
    { text: t("Bu ürünü kime, nasıl anlatmalıyım?") },
    { text: t("Bir lansman için kısa bir plan hazırla.") },
    { text: t("Hedef kitlem için üç farklı mesaj fikri ver.") },
  ],
  copywriter: [
    { text: t("Bu ürün için üç başlık fikri yaz.") },
    { text: t("Yeni sürüm için kısa bir duyuru yaz.") },
    { text: t("Bu metni daha kısa ve akıcı hale getir.") },
  ],
  "chief-of-staff": [
    { text: t("Bugünkü işlerimi önem sırasına göre sırala.") },
    { text: t("Bu hafta neleri unutmamalıyım?") },
    { text: t("Yarınki işler için beni hazırla.") },
  ],
  companion: [
    { text: t("Bugün biraz konuşalım, aklımda bir şey var.") },
    { text: t("Bir kararı birlikte düşünelim.") },
    { text: t("Bana ilginç bir şey anlat.") },
  ],
  influencer: [
    { text: t("Bu hafta için üç paylaşım fikri ver.") },
    { text: t("Şu konu için kısa bir gönderi yaz.") },
    { text: t("Videom için kısa bir açıklama ve etiket öner.") },
  ],
  "satis-elemani": [
    { text: t("Gelen müşteri e-postalarını oku ve her birini tek cümleyle özetle."), needsMail: true },
    { text: t("Şu müşteriye kısa bir teklif metni hazırla.") },
    { text: t("Fiyat itirazına nazik bir yanıt öner.") },
    { text: t("Cevap bekleyen müşterileri listele."), needsMail: true },
  ],
  yazilimci: CODE_PROMPTS,
  "ik-uzmani": [
    { text: t("Gelen başvuru e-postalarını oku, adayları kısa bir listeye çıkar."), needsMail: true },
    { text: t("Yazılım geliştirici pozisyonu için bir iş ilanı yaz.") },
    { text: t("Bu pozisyon için mülakat soruları hazırla.") },
    { text: t("Adaya mülakat daveti için kibar bir yanıt taslağı yaz.") },
  ],
  "kisisel-asistan": [
    { text: t("Gelen e-postalarımı oku, cevap bekleyenleri ve acil olanları ayır."), needsMail: true },
    { text: t("Çok yazan ve cevap vermediğim markaları bul."), needsMail: true },
    { text: t("Amadeus Ekler klasöründeki dosyayı ekleyip mail at."), needsMail: true },
    { text: t("Notlarımda şu konuyla ilgili ne var, bul.") },
    { text: t("Şu konuyu web'de ara ve kaynaklarıyla özetle.") },
  ],
};

export function hasMailApp(skillIds: readonly string[] | undefined, skills: readonly DashboardSkill[]): boolean {
  return (skillIds ?? []).some((id) => {
    const skill = skills.find((item) => item.id === id && item.type === "mcp" && item.active);
    return skill !== undefined && /gmail/u.test(`${skill.name} ${skill.id}`.toLocaleLowerCase("en-US"));
  });
}

// A bot made from a template and saved with a taken id ends in -2, -3 ...
// A custom bot has no examples: nothing true can be said about what it does.
export function botPromptsFor(agentId: string, mail: boolean): string[] {
  const id = agentId.toLocaleLowerCase("en-US");
  const prompts = PROMPTS[id] ?? PROMPTS[id.replace(/-\d+$/u, "")] ?? [];
  return prompts.filter((prompt) => mail || !prompt.needsMail).slice(0, 4).map((prompt) => prompt.text);
}
