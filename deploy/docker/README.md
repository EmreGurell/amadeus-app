# Amadeus: Docker ile sunucu kurulumu (S6)

Tek bir Docker sunucusunda backend + gateway + Caddy (TLS'li ters vekil). Geliştirme
için olan `remote-dev.compose.yml` ayrı kalır; bu dosyalar üretime yakın kurulum içindir.

```
internet ──443──> Caddy (proxy) ──> backend :3100 ──(aynı ağ ad alanı, loopback)──> gateway :8080
```

- Dışarı yalnız `proxy` port yayımlar (80/443). Backend'in yayımlanmış portu yoktur;
  gateway yalnız ortak loopback'te dinler (`-behind-tls-proxy`) ve hiçbir yerden
  doğrudan erişilemez. İstemciler gateway'e backend'in `/gateway` vekiliyle, oturum
  (giriş) açarak ulaşır.
- Backend ile gateway'in ortak ağ alanının sahibi `net` servisidir; başka işi yoktur.
  Böylece ikisinden biri tek başına yeniden başlayınca bağlantı kopmaz.
  `net`'i tek başına yeniden başlatma; gerekirse hepsini (`./prod.sh restart`).
- Hiçbir servis root çalışmaz (uid 1000). Tek istisna `volume-init`: volume'leri uid 1000'e
  verip çıkan bir kerelik kap. Kök dosya sistemi salt okunur, tüm Linux yetenekleri
  düşürülmüş (Caddy'de yalnız `NET_BIND_SERVICE`).
- Kalıcı volume'ler: `backend-data` (`dashboard.db`), `gateway-data` (`harness/` altında
  `chat-journal.db`, `history.db`, `events.db`, `rooms.db`; `state/`, `receipts/`, ...),
  `gateway-accounts` (hesap CLI girişleri), `gateway-secrets` (skill sırları),
  `caddy-data` (TLS sertifikaları).
- Gateway imajında `claude` ve `codex` programları, ripgrep, PDF okuma araçları ve botların
  tarayıcısı (chromium-headless-shell) vardır. Programların listesi `AMADEUS_AGENT_CLIS`;
  sürümleri imaj derlenirken alınır. Yalnız onları yenilemek için
  `./prod.sh build --no-cache gateway`, ardından `./prod.sh up`.

## Dokploy ile kurulum

Sunucuyu Dokploy yönetiyorsa 80/443 onun Traefik'indedir; `dokploy.compose.yml` kullanılır
(proxy yok, port yayımlamaz, bellek ve işlemci sınırlı). `prod.sh up` kullanılmaz.

1. Bilgisayarında: `./prod.sh init --domain <alan-adı> --username <ad>` (parolayı sorar), sonra
   `./prod.sh dokploy-env | pbcopy`. Panoda sır vardır.
2. Dokploy'da bir Compose servisi: kaynak bu depo, yol `./deploy/docker/dokploy.compose.yml`,
   Environment kutusuna panoyu yapıştır. "Isolated deployment" ve "randomize" kapalı kalsın.
3. Domains: servis `net`, port `3100`, HTTPS açık (Let's Encrypt).
4. Deploy. Sınırlar `AMADEUS_GATEWAY_MEMORY` (3g), `AMADEUS_GATEWAY_CPUS` (2),
   `AMADEUS_BACKEND_MEMORY` (768m), `AMADEUS_BACKEND_CPUS` (1) ile değişir.

Dokploy'un ve sunucunun yöneticileri ortam değerlerini, hesap girişlerini ve sohbetleri
okuyabilir. `backup.sh` bu kurulumla konuşmaz; yedek ayrıca kurulmalıdır.

## Hesap girişi (Claude, Codex)

Masaüstü uygulamasında Hesaplar sayfasında ortam olarak sunucuyu seç ve girişi başlat.

- **Claude:** açılan sayfada izin verince bir kod gösterilir; kodun tamamını (ortasındaki `#`
  dahil) uygulamadaki alana yapıştır.
- **Codex:** uygulamanın gösterdiği kodu açılan sayfaya yaz.

Girişler `gateway-accounts` volume'ünde durur ve yedeğe girer.

## Komut koruması

Botların komutları ve tarayıcısı Landlock ile kapatılır; ek yetki istemez. Linux 6.2 ister,
tarayıcı ve ağı kapalı komutlar 6.7 (Ubuntu 24.04 uygundur, Debian 12'nin 6.1 çekirdeği
değildir). `AMADEUS_BASH_SANDBOX=strict` (varsayılan) koruma kurulamıyorsa komutu
çalıştırmaz. Korumadaki komut hesap girişlerini, sırları, gateway'in veritabanlarını ve başka
sohbetlerin dosyalarını okuyamaz; yalnız kendi çalışma klasörüne, `/tmp`'ye ve önbelleklere yazar.

macOS'a göre eksikleri:

- Ada göre kurallar yoktur: çalışma klasörünün içindeki `.git/hooks`, `.git/config` ve
  anahtar adlı dosyalar komutlara açıktır.
- "Yalnız şu siteler" ağ ayarı kurulamaz; o ayar seçiliyken komut çalışmaz.
- Ağ kapalıyken UDP (DNS dahil) ancak çok yeni çekirdeklerde (Landlock 10) kapanır.
- Dosya yollu yerel soketler Landlock 9'dan önce kapanmaz. Pakette böyle bir soket yoktur;
  gateway'e dışarıdan soket (ör. `docker.sock`) bağlama.

## Telefondan kendi bilgisayarına ulaşma

Sunucu, telefonla evdeki ya da işteki bilgisayarın arasında aktarıcı olabilir. Ek ayar gerekmez: `AMADEUS_GATEWAY_PROXY=on` iken backend `/link/host` ve `/link/phone/...` yollarında WebSocket bağlantısı kabul eder; önündeki vekil WebSocket'i geçirmelidir (Caddy ve Traefik kendiliğinden geçirir).

- Bilgisayar sunucuya kendisi bağlanır; bilgisayarda açık kapı olmaz. Masaüstünde Ayarlar > Cihazlar > "Bu bilgisayara telefondan ulaş" ile açılır, varsayılan kapalıdır.
- İçerik telefonla bilgisayar arasında şifrelidir. Anahtar karekodla elden geçer, sunucuya hiç gönderilmez. Sunucu yalnız kimin ne zaman bağlı olduğunu ve ne kadar veri geçtiğini görür.
- Bilgisayarın sunucudaki cihaz kaydı iptal edilirse bağlantı kesilir.

## Bildirimler

Telefona "onay bekliyor" ve "haber var" bildirimi için bir gönderici gerekir: Telegram botu ya
da Apple push anahtarı. Uygulamada sunucuya bağlıyken bildirim ayarlarından girilir ve
`gateway-secrets` volume'ünde durur. Gönderici kurulunca bildirimler kendiliğinden açılır;
`AMADEUS_PUSH_APPROVALS=0` ve `AMADEUS_PUSH_NOTICES=0` kapalı tutar.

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
hesap girişleri imajda bulunmaz. Gerçek uzak kurulum ve smoke testi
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
  kurulur); tarayıcı ve indirme önbellekleri (`browser/`, `home/.cache`, `home/.npm`, `home/go`); `caddy-data` (sertifikalar yeniden alınır).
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
| Sohbette "no available account" | Sunucuda hesap girişi yapılmamış (yukarıda "Hesap girişi"). |
| "command not found" (`claude`, `codex`) | `AMADEUS_AGENT_CLIS` boş derlenmiş; doldur, `./prod.sh up`. |
| Bot komut çalıştıramıyor, koruma kurulamadı diyor | `uname -r`: 6.2'den eski çekirdek. Sistemi yükselt; `AMADEUS_BASH_SANDBOX=auto` korumasız çalıştırır. |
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
