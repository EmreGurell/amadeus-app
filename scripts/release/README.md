# Sürüm çıkarmak

Uygulama kendini GitHub sürümlerinden günceller: açılırken küçük pencerede (`src-tauri/src/launch.rs`) ya da
açıkken sol alttaki düğmeyle. Windows'ta kurulum penceresi görünmez (`finish_update.rs`), ilk kurulum da soru sormaz
(`windows/installer-hooks.nsh`). İki kanal var; hangisine gideceğini etiket söyler:

| Etiket | Kanal |
|---|---|
| `v1.2.3-beta.1` | Beta |
| `v1.2.3` | Kararlı (beta kullananlara da gider) |

```bash
git tag -a v1.2.3-beta.1 -m "Bu sürümde: …"   # yazı, uygulamada güncellemenin altında görünür
git push origin v1.2.3-beta.1
```

Gerisini `.github/workflows/release.yml` yapar: macOS (Apple çipli ve Intel) ile Windows paketlerini
derler, imzalar, yayımlar. Paketlerden biri çıkmazsa hiçbiri yayımlanmaz.

## Bir kez yapılacaklar

Depo ayarlarında `release` adlı bir ortam (environment) aç, şu sırları ona ekle:

| Sır | Ne |
|---|---|
| `TAURI_SIGNING_PRIVATE_KEY` | Güncelleme anahtarının (`updater.key`) içeriği |
| `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` | O anahtarın parolası |
| `APPLE_CERTIFICATE`, `APPLE_CERTIFICATE_PASSWORD` | "Developer ID Application" sertifikası (.p12, base64) ve parolası |
| `APPLE_API_ISSUER`, `APPLE_API_KEY`, `APPLE_API_KEY_FILE` | App Store Connect anahtarı: yayıncı kimliği, anahtar kimliği, .p8 içeriği (Apple onayı için) |

- **Güncelleme anahtarını kaybetme.** Kurulu uygulamalar yalnız bu anahtarla imzalanmış güncellemeyi
  kabul eder; kaybolursa herkesin yeni sürümü elle kurması gerekir. Herkese açık yarısı `tauri.conf.json` içindedir.
- Apple sertifikası olmadan yalnız beta çıkar; macOS o betayı kullanıcı elle izin verene kadar açmaz.
- Windows paketi imzasızdır: ilk kurulumda SmartScreen uyarısı çıkar.
- Depo herkese açık olmalı; kapalı depodaki sürümleri uygulama göremez.

## Paketin içi

`build-runtime.mjs`, `dist-release/runtime` klasörünü hazırlar: Node, backend, gateway. Uygulama bunları
`src-tauri/src/bundled.rs` ile açar. Kaynaktan çalışan kopyayla portları (47610, 47611), klasörleri
(`~/.amadeus/app`, `~/.amadeus/secrets/app`, `~/.amadeus-app`) ve uygulama kimliği ayrıdır; ikisi yan yana çalışır.

Kendi bilgisayarında denemek için:

```bash
node scripts/release/build-runtime.mjs
cd apps/dashboard-v2/src-tauri && cargo test --lib --features standalone packaged_services -- --ignored
```
