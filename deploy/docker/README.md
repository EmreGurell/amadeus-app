# Amadeus: Docker ile sunucu kurulumu (S6)

Tek bir Docker sunucusunda backend + gateway + Caddy (TLS'li ters vekil). Geliştirme
için olan `remote-dev.compose.yml` ayrı kalır; bu dosyalar üretime yakın kurulum içindir.

```
internet ──443──> Caddy (proxy) ──> backend :3100 ──(aynı ağ ad alanı, loopback)──> gateway :8080
```

- Dışarı yalnız `proxy` port yayımlar (80/443). Backend'in yayımlanmış portu yoktur;
  gateway yalnız backend'in loopback'inde dinler (`-behind-tls-proxy`) ve hiçbir yerden
  doğrudan erişilemez. İstemciler gateway'e backend'in `/gateway` vekiliyle, oturum
  (giriş) açarak ulaşır.
- Hiçbir servis root çalışmaz (uid 1000). Tek istisna `volume-init`: volume'leri uid 1000'e
  verip çıkan bir kerelik kap. Kök dosya sistemi salt okunur, tüm Linux yetenekleri
  düşürülmüş (Caddy'de yalnız `NET_BIND_SERVICE`).
- Kalıcı volume'ler: `backend-data` (`dashboard.db`), `gateway-data` (`harness/` altında
  `chat-journal.db`, `history.db`, `events.db`, `rooms.db`; `state/`, `receipts/`, ...),
  `gateway-accounts` (hesap CLI girişleri), `gateway-secrets` (skill sırları),
  `caddy-data` (TLS sertifikaları).
- `claude`/`codex` CLI'ları imajda yok (S1 kararı). Sohbet turu bu yüzden "no available
  account" ile düşer; gerekirse `gateway.Dockerfile` içindeki `AGENT_CLIS` build arg'ı.

## Zamanlanmış sunucu görevleri

Üretim gateway'i yerel backend'in görev kuyruğunu `-tasks-source` ile izler. Backend'deki
tek scheduler zamanı gelen kurallardan görev üretir; yalnız uygun `server` veya `any`
görevleri bu gateway talep eder. Masaüstündeki ayrı veritabanı sunucuyla kendiliğinden
birleşmez; kuralları hedef ortamda yönetin. Birden fazla backend replikasıyla aynı
veritabanını paylaşma, özellikle connector gözlemi ve yeniden teslim için desteklenen
bir lider seçimi değildir; bu kit tek backend sahibi varsayar.

Görevler varsayılan en fazla iki saat duvar süresiyle çalışır; onay bekleme de bu süreye
dahildir. Gateway `-task-max-wall-time` pozitif Go süre değeriyle ayarlanabilir. Süre
sınırı maliyet veya fatura tavanı değildir. İptal istenir; durdurmanın doğrulanamadığı
hatalar görevde açıkça görünür. Oda tur/maliyet limitlerinin mevcut varsayılanı değişmez.

Görev çalışma kökü `/gateway/workspaces`, yeni worktree'ler bunun altındaki
`worktrees` dizinindedir. Proje deposu ve gerekli erişim bilgileri bu ortamda bulunmalıdır;
CLI'lar ve provider hesapları imaja otomatik eklenmez. Gerçek uzak kurulum ve smoke testi
ayrıca doğrulanmalıdır.

## Gereksinimler

Docker Engine + Compose v2 (`docker compose`), `openssl`, `bash`, `gzip`. Gerçek sunucuda
alan adının A/AAAA kaydı sunucuya bakmalı ve 80 ile 443 dışarıdan açık olmalı
(Let's Encrypt doğrulaması için).

## Kurulum

```bash
cd deploy/docker
./prod.sh init --domain amadeus.example.com --username <sahip-kullanici>
```

`init` parolayı terminalden sorar (gizli, iki kez) ya da stdin'den okur; hiçbir zaman
argüman ya da dosya olarak geçmez ve yazdırılmaz. Sonuç `prod.env` (mod 600, git dışı):
sahip kullanıcı, parola **hash'i**, rastgele `AMADEUS_GATEWAY_TOKEN` ve
`AMADEUS_TASKS_TOKEN`, alan adı. Elle yazmak istersen `prod.env.example`'a bak; hash'i
`./prod.sh hash` verir (parola stdin'den). Hash `$` içerir, tek tırnakta kalmalı.

```bash
./prod.sh preflight # sırları basmadan ortamı, Docker ve Compose'u kontrol eder
./prod.sh up        # ön kontrol sonrası derler, başlatır ve sağlığı bekler
./prod.sh ps
./prod.sh logs -f backend
```

Ön kontrol servisleri başlatmaz veya yapılandırmayı değiştirmez. Docker erişimini, gerekli ortam değerlerini ve Compose yapılandırmasını sınar; `lsof` varsa dinlenen TCP portları için uyarır. Dolu port çalışan stack'e ait olabilir; uyarıyı inceleyin. DNS, TLS ve uzak makine erişimi ayrıca doğrulanmalıdır. `AMADEUS_ENV_FILE` ile seçilen dosya hem Compose değişkenleri hem de servislerin ortamı için kullanılır.

Aynı makinede TLS'siz deneme: `./prod.sh init --local --username x` (Caddy `http://localhost`,
yalnız `127.0.0.1:8080`'e bağlanır). **Başkalarının erişebildiği bir sunucuda kullanma.**

Giriş: istemcide sunucu adresi `https://amadeus.example.com`, kullanıcı/parola
`init`'te verdiklerin. Sahip `prod.env`'de tanımlıdır; kayıt/kurulum ucu açık bırakılmaz.

## Güncelleme

```bash
git pull
./prod.sh update    # önce yedek alır, sonra yeniden derleyip başlatır
```

Veritabanı migration'ı yeni sürümün ilk açılışında gerçek veriye uygulanır; `update`'in aldığı
yedek geri dönüş yoludur. Geri dönmek için: eski commit'e geç, `./restore.sh <yedek>`.

## Yedek

```bash
./backup.sh                        # çalışırken güvenli
./backup.sh --verify backups/amadeus-backup-20261027-225952.tar.gz
```

- Her SQLite dosyası (`dashboard.db`, `chat-journal.db`, `history.db`, `events.db`,
  `rooms.db`) SQLite'ın çevrim içi yedek API'siyle tutarlı alınır (WAL dahil, servisleri
  durdurmaya gerek yok); her kopya `PRAGMA integrity_check`'ten geçer. Diğer dosyalar
  (state, receipts, hesap girişleri, sırlar) olduğu gibi kopyalanır; sürekli eklenen
  `.jsonl` günlükleri tek dosya olarak anlık alınır.
- Arşivde her dosyanın SHA-256'sı var. Betik bitmiş dosyayı yeniden okuyup doğrular
  (gzip, SHA-256 yan dosyası, özetler, bütünlük, tablo satır sayıları); doğrulanmayan
  yedek saklanmaz.
- Saklama: en yeni `AMADEUS_BACKUP_KEEP` (varsayılan 14) yedek kalır, eskiler silinir.
  Konum `AMADEUS_BACKUP_DIR` (varsayılan `deploy/docker/backups`, mod 700/600).
- Yedeğe girmeyenler: `work/` (görev worktree'leri) ve `vault-clone/` (git'ten yeniden
  kurulur); `caddy-data` (sertifikalar yeniden alınır).
- Zamanlama (günlük 03:17):
  `17 3 * * * /yol/deploy/docker/backup.sh >>/var/log/amadeus-backup.log 2>&1`
- **Yedek sunucuda kalırsa yedek değildir.** Dışarı kopyala ve şifrele, ör.
  `age -r <acik-anahtar> -o x.age yedek.tar.gz` ya da `gpg -c`, sonra `rclone`/`scp`.
  Arşiv sahip verisini, hesap girişlerini ve sırları açık içerir; `prod.env` gibi koru.

## Geri yükleme

```bash
./restore.sh backups/amadeus-backup-<tarih>.tar.gz
```

Sırayla: arşivi doğrular (hiçbir şey değişmez) → proxy/gateway/backend'i durdurur →
mevcut verinin güvenlik yedeğini alır (`amadeus-prerestore-*`, son 3 tutulur) → volume
içeriğini arşivdekiyle **değiştirir** → servisleri başlatıp sağlıklı olmasını bekler.
`EVET` yazman istenir (`--yes` ile atlanır). Yeni bir sunucuya taşımak için de aynısı:
repoyu çek, `prod.env`'i koy (ya da `init`), yedeği kopyala, `./restore.sh`.

Tatbikat yap: yedeğin değeri geri yüklenebildiğinde vardır.

## Sorun giderme

| Belirti | Bak |
|---|---|
| `backend ... unhealthy` | `./prod.sh logs backend`. `AMADEUS_PUBLIC_HOSTS`/`AMADEUS_OWNER_*` eksikse ya da hash bozuksa (tek tırnak!) başlamaz. |
| Gateway başlamıyor: "missing secure configuration" | `AMADEUS_GATEWAY_TOKEN` boş. |
| Gateway logu: `skills: ... status 400` | Backend `Host` reddediyor; compose `127.0.0.1`'i otomatik ekler, `AMADEUS_PUBLIC_HOSTS`'u elle bozma. |
| İstemci "invalid host" / 400 | İstemcinin yazdığı ad `AMADEUS_PUBLIC_HOSTS`'ta yok (port yazılmaz). |
| Sertifika alınamıyor | `./prod.sh logs proxy`; DNS sunucuya bakıyor mu, 80/443 dışarıdan açık mı? Tekrar tekrar denemek Let's Encrypt hız sınırına takılır; denemeyi Caddy'nin `acme_ca` staging adresiyle yap. |
| Sohbette "no available account" | Beklenen: imajda CLI yok / hesap girişi yapılmamış. |
| `permission denied` volume'de | `./prod.sh run --rm volume-init` (sahipliği uid 1000'e verir; `up` zaten çalıştırır). |
| Hepsini sıfırdan | `./prod.sh down -v` **tüm veriyi siler**; önce `./backup.sh`. |

## Güvenlik kontrol listesi

- [ ] `prod.env` mod 600, git'te değil (`git status` temiz, `git check-ignore deploy/docker/prod.env`).
- [ ] Parola uzun ve tek kullanımlık; geçmişte bir yere yazıldıysa değiştir (`init --force` hash'i ve token'ları yeniler).
- [ ] `AMADEUS_GATEWAY_TOKEN`, `AMADEUS_TASKS_TOKEN` rastgele 32+ bayt (init üretir), kimseyle paylaşılmaz.
- [ ] `AMADEUS_SITE_ADDRESS` gerçek alan adı (TLS açık); `http://...` yalnız yerel deneme için.
- [ ] Sunucu güvenlik duvarında yalnız 22 (mümkünse kısıtlı), 80, 443 açık. 3100/8080 dışarıya açılmaz
      (`docker ps` çıktısında yalnız `proxy` portları görünmeli).
      Docker, `ufw`'yi atlayarak port yayımlayabilir; yayımlanan portları `docker ps` ile doğrula.
- [ ] Yedekler sunucu dışına şifreli kopyalanıyor; en az bir geri yükleme tatbikatı yapıldı.
- [ ] Yedek zamanlaması (cron/systemd timer) kurulu, `backup.log` düzenli bakılıyor.
- [ ] İmajlar düzenli yeniden derleniyor (`./prod.sh update`); Docker ve işletim sistemi güncel.
- [ ] Sunucuya hesap CLI girişi yapılırsa o girişler `gateway-accounts` volume'ünde durur ve yedeğe girer; yedek buna göre korunur.
- [ ] HSTS: HTTPS sorunsuz çalıştıktan sonra Caddyfile'a `Strict-Transport-Security` başlığı eklenebilir (geri alması zordur, bilerek ekle).
