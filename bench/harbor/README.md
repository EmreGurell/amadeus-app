# Harbor ile Amadeus benchmark'ı

Amadeus'un bugünkü native döngüsünü Harbor'da bir konteynerde koşturup başarı, token ve maliyet toplar.
Bu bir **taban ölçümüdür**: harness davranışı değişmez, ajana göreve veya veri setine özgü ipucu verilmez.

## Ön koşullar

- Harbor 0.25.x (`harbor` komutu; burada `~/.local/share/uv/tools/harbor` altında kurulu).
- Docker çalışıyor olmalı (koşu için; adaptörün testleri Docker istemez).
- Anthropic modeli için `ANTHROPIC_API_KEY` **koşuyu başlatan kabuğun ortamında** export edilmiş olmalı. `--ae ANTHROPIC_API_KEY=...`
  ile verme: Harbor `--ae` değerlerini ajanın çalıştırdığı her komutun ortamına koyar, model `env` çalıştırınca anahtarı görür.
  Adaptör anahtarı konteynere 0600 bir dosya olarak yükler; hiçbir komutun satırına ya da ortamına koymaz.
  Dikkat: `full_auto` modunda model o dosyayı okuyabilir, yani anahtar koşu dökümüne (`jobs/`) düşebilir.
  `jobs/` bu yüzden git dışıdır; dökümleri paylaşmadan önce tara ve benchmark için harcama sınırı olan ayrı bir anahtar kullan.
- Codex/ChatGPT aboneliğiyle koşu için API anahtarı gerekmez; aşağıdaki “Codex hesabıyla koşu” bölümüne bak.
- Go (Linux binary'lerini derlemek için).

## Derleme

```sh
bench/harbor/build.sh
```

`CGO_ENABLED=0` ile `linux/amd64` ve `linux/arm64` için `./cmd/amadeus` derler →
`bench/harbor/dist/amadeus-linux-{amd64,arm64}` (git dışı). Adaptör konteynerde `uname -m` ile doğrusunu seçer ve
`/usr/local/bin/amadeus` olarak kurar. Binary'ler başka bir dizindeyse `AMADEUS_BINARY_DIR=...` ya da `--ak binary_dir=...`.

## Koşular

Aynı model ve aynı set; yalnız ajan değişir. Repo kökünden:

```sh
# 1) Amadeus (native döngü)
PYTHONPATH=bench/harbor harbor run -d terminal-bench-sample@2.0 \
  -a amadeus_agent:AmadeusAgent -m anthropic/claude-sonnet-5-5

# 2) Claude Code
harbor run -d terminal-bench-sample@2.0 -a claude-code -m anthropic/claude-sonnet-5-5

# 3) Terminus-2
harbor run -d terminal-bench-sample@2.0 -a terminus-2 -m anthropic/claude-sonnet-5-5
```

`PYTHONPATH=bench/harbor` ayrı bir dizin olduğu için gerekli: Harbor ajan sınıfını `modül:Sınıf` olarak içe aktarır.
Klasörün adı `harbor` olsa da `bench/` PYTHONPATH'e eklenmez, gerçek `harbor` paketiyle çakışmaz.

Anthropic yolunda her deneme tek hesaplı `accounts.yaml` (Anthropic, api-key) ve tek ajanlı `agents.yaml`
(`bench`, `engine: native`) kullanır; `-approval-mode full_auto` ile çalışır. Ev dizini konteynerde
`/tmp/amadeus-home` olur. Codex hesabı için üretilen roster ve auth ayrıntısı sonraki bölümde.

### Codex hesabıyla koşu

`openai/<slug>` modeli Amadeus'un native OpenAI sağlayıcısını ve host'taki Codex CLI abonelik oturumunu kullanır.
Bu adaptörün güncel model listesi `gpt-6-luna`, `gpt-5.6-terra`, `gpt-5.6-luna`; Harbor'a provider önekli model
verilir, Amadeus'un `-model` bayrağına yalnız slug geçer. Sıralı koşuda `AGENTS` değerini `amadeus` yapın:
`claude-code` ve `terminus-2` Anthropic anahtarı gerektirdiğinden bu modelle birlikte açıkça reddedilir.

```sh
CODEX_AUTH_FILE="$HOME/.amadeus-test/codex-1/auth.json" \
  MODEL=openai/gpt-6-luna AGENTS=amadeus JOB_PREFIX=k3-gpt6-luna \
  bench/harbor/run_seq.sh
```

`CODEX_AUTH_FILE` verilmezse host'ta `~/.amadeus-test/codex-1/auth.json` okunur. Dosya her deneme başladığında
yeniden okunur; böylece host'ta yenilenen access token sonraki denemeye alınır. Adaptör konteynere yalnız
`auth_mode`, `tokens.access_token` ve varsa `tokens.account_id` alanlarını yükler; `refresh_token` ve `id_token`
yüklenmez. `auth.json` mevcut `_upload_config_text` yolu üzerinden aktarılır ve konteynerde `0600` yapılır.
Token komut satırına ya da komut ortamına konmaz. `full_auto` modelin auth dosyasını okumasına izin verir; model
access token'ı yazdırırsa `jobs/` altındaki `amadeus.txt` veya Harbor kayıtlarına düşebilir. Sonuçları paylaşmadan
önce bu kayıtları inceleyin.

Kurulu Harbor'ın yerleşik Codex ajanı da auth dosyası desteği sağlar: `harbor/agents/installed/codex.py` içinde
`CODEX_AUTH_JSON_PATH` ile seçilen dosyayı (değişken yoksa `~/.codex/auth.json`) konteynere tam haliyle
`$CODEX_HOME/secrets/auth.json` konumuna yükler, `0600` yapar ve `$CODEX_HOME/auth.json` yoluna bağlar. Bu
benchmark adaptörü ise aynı Codex/ChatGPT oturumundan yalnız Amadeus native sağlayıcısının okuduğu alanları
aktarır. Buradaki `CODEX_AUTH_FILE`, Harbor'ın yerleşik ajanındaki `CODEX_AUTH_JSON_PATH` değişkeninden ayrıdır.

## Sıralı koşucu: `run_seq.sh`

Karşılaştırma koşuları için bunu kullan. Görev → ajan → deneme sırasıyla, aynı anda tek deneme (`-n 1`) koşar;
kesilirse aynı komutla kaldığı yerden sürer.

```sh
bench/harbor/run_seq.sh --dry-run   # hiçbir şey çalıştırmadan planı yazdırır (koşacak / atlanacak)
bench/harbor/run_seq.sh             # koşar
K=5 JOB_PREFIX=k5-sonnet MODEL=anthropic/claude-sonnet-5-5 bench/harbor/run_seq.sh
```

| Değişken | Varsayılan | Anlamı |
|---|---|---|
| `MODEL` | `anthropic/claude-haiku-5-5` | |
| `DATASET` | `terminal-bench-sample@2.0` | |
| `AGENTS` | `amadeus claude-code terminus-2` | boşlukla ayrılmış; `amadeus` adaptöre (`amadeus_agent:AmadeusAgent`) çevrilir |
| `TASKS` | sample setindeki 10 görev | boşlukla ayrılmış |
| `K` | `3` | (ajan, görev) başına geçerli deneme sayısı |
| `JOB_PREFIX` | `k3-haiku` | sonuçlar `jobs/<önek>-<ajan>/`, atılanlar `jobs/aborted-<önek>/` |
| `MIN_FREE_GB` | `15` | her denemeden önce boş disk alt sınırı |
| `LOG_DIR` | `.context/bench-logs` | `<önek>-seq.log`, deneme başına harbor çıktısı, durum dosyası `<önek>.done` |
| `ANTHROPIC_API_KEY` | — | yoksa `ANTHROPIC_API_KEY_FILE` (varsayılan `~/.amadeus/secrets/anthropic-bench`) okunur; anahtar yazdırılmaz |
| `CODEX_AUTH_FILE` | — | `openai/` modeli için host Codex `auth.json`; varsayılan `~/.amadeus-test/codex-1/auth.json`; her denemede taze okunur |

Test ve özel ortam için ayrıca: `JOBS_DIR` (`jobs`), `HARBOR`, `DOCKER`, `DISK_PATH`, `NET_URLS`, `RETRY_SLEEP` (60),
`IMAGE_TEMPLATE` (`ghcr.io/laude-institute/terminal-bench/{task}:2.0`).

Davranış:
- **Kaldığı yerden:** bir (ajan, görev) için `jobs/<önek>-<ajan>/<görev>__*/result.json` sayısı K'ya ulaştıysa atlanır;
  eksikse sıradaki deneme numarasından devam edilir.
- **Disk koruması:** boş alan `MIN_FREE_GB` altına inerse koşu durur (çıkış 2). Görev imajı ancak bütün ajanlar o
  görevde K sonuca ulaşınca silinir (`docker rmi`).
- **Ağ koruması:** her denemeden önce seçilen modele göre Anthropic API veya Codex modelleri uç noktası ve ghcr.io yoklanır.
  Anthropic yolunda ayrıca downloads.claude.ai kontrol edilir; OpenAI yolunda gerekmez. Ağ yoksa 30 sn arayla
  bekler, 1 saat sonra durur (çıkış 3).
- **Altyapı hatası:** deneme sonuç üretmezse ya da `exception_info` türü `NetworkConnectionError`/`RuntimeError`
  ise (ya da ajan hiç çalışmadan hata verdiyse) sonuç `jobs/aborted-<önek>/` altına taşınır, 60 sn beklenir, deneme başına en çok 3 kez tekrarlanır.
  Üçü de düşerse o (ajan, görev) eksik kalır, koşu sıradaki işle sürer.
- **Durum:** sonda `LOG_DIR/<önek>.done` dosyasına `done` ya da `incomplete:<eksik deneme sayısı>` yazılır; sayı
  diskteki sonuçlardan yeniden hesaplanır, eksik koşu hiçbir koşulda `done` olmaz. Çıkış kodu yalnız `done` ise 0.

Koşucu ve `report.py` aynı kuralı kullanır (`report.py --is-infra`): `NetworkConnectionError`/`RuntimeError` her
zaman altyapı hatasıdır; başka bir hata (ör. `NonZeroAgentExitCodeError`) yalnız ajan hiç çalışmadıysa (token yok,
`usage.json` yok; kurulum adımı düştü). Ajan çalıştıktan sonra gelen hata ve zaman aşımı başarısızlıktır, K'ya girer.

Testi (ağ, Docker, gerçek harbor gerekmez; sahte `jobs/` ağacı ve sahte `harbor` betiği):

```sh
bench/harbor/test_run_seq.sh
```

### Apple işlemcili Mac: qemu görevleri ölçülemez

Görev imajları x86 (`linux/amd64`); Apple işlemcili Mac'te Docker bunları Rosetta ile çalıştırır. `qemu-startup` ve
`qemu-alpine-ssh` görevlerinde konteyner içindeki QEMU `rosetta error: Unimplemented syscall number 282` ile çıkar,
yani görev ajandan bağımsız olarak çözülemez. Bu iki görev ancak x86 Linux makinede ya da bulut ortamında ölçülür;
Mac'te koşulan sonuçlarda raporlarken `--exclude-task` ile çıkar ve notta belirt.

## Rapor: `report.py`

```sh
python3 bench/harbor/report.py jobs/k3-haiku-amadeus jobs/k3-haiku-claude-code jobs/k3-haiku-terminus-2 \
  --exclude-task qemu-startup --exclude-task qemu-alpine-ssh
```

- Bağımlılıksız (yalnız stdlib), sistem `python3` 3.9 ile çalışır.
- **Birden çok deneme:** denemeler ajan + model bazında birleştirilir; aynı ajanın birden çok iş dizini verilebilir.
  Görev hücresi `2/3 geçti · ort. 0,012 $`; tek deneme varsa `geçti · 0,012 $`.
- **Özet:** "Geçme oranı" görev başına geçme oranlarının ortalamasıdır (pass@1 tahmini); "Her denemede geçen" bütün
  geçerli denemeleri geçen görev sayısıdır.
- **Altyapı hatası:** `exception_info` dolu ve türü `AgentTimeoutError` olmayan deneme orandan düşülür, ayrı sayılır.
  Zaman aşımı başarısızlıktır.
- **Maliyet:** ajan bildirdiyse o; bildirmediyse token × liste fiyatı, hücrede `~` ile. Tahmin önbelleği bilir:
  önbellek okuma giriş fiyatının 0,1 katı, önbellek yazma 1,25 katı (5 dakikalık TTL). Kaynak sırası: deneme
  dizinindeki `agent/usage.json`, yoksa Harbor bağlamı (`n_input_tokens` önbellek dahil, `n_cache_tokens` okuma).
- `--exclude-task <ad>` (tekrarlanabilir): görevi tablolardan ve oranlardan çıkarır.

Testi: `cd bench/harbor && python3 -m unittest test_report`.

## Sonuçlar nereye yazılır

- Harbor: `jobs/<job-id>/` (varsayılan `./jobs`), her deneme için `<görev>__<id>/` altında `result.json`, `agent/`, `verifier/`.
- Amadeus'a özgü, deneme klasörünün `agent/` altında:
  - `usage.json` — token, tur, araç çağrısı, süre, hata (şema: `schema_version: 2`). `input_tokens` önbelleksiz
    giriştir (Anthropic'in döndürdüğü gibi); `cache_read_input_tokens` ve `cache_creation_input_tokens` ayrıdır.
    v1 dosyalarında bu iki alan yoktur ("ölçülmedi"); v2'de 0 "önbellek kullanılmadı" demektir.
  - `amadeus.txt` — stdout ve stderr birleşik döküm.
- Adaptör `usage.json`'u Harbor'ın `AgentContext`'ine yazar; `result.json`'da `agent_result` altında görünür.
  Harbor'ın anlamıyla (yerleşik claude-code ajanı gibi): `n_input_tokens` = önbelleksiz giriş + önbellek okuma +
  önbellek yazma, `n_cache_tokens` = önbellek okuma. v1 dosyasında `n_input_tokens` = `input_tokens`,
  `n_cache_tokens` boş. Ham ayrım `agent_result.metadata.amadeus` altında da durur.

## Bilinen eksikler

- **`cost_usd` boştur (null).** Anthropic sağlayıcısı koşuyu fiyatlamıyor; $/görev token sayılarından hesaplanmalı.
- **Önbellek TTL'si ayrılmıyor.** Akış önbellek yazmayı tek sayı olarak veriyor; `report.py` 5 dakikalık TTL
  çarpanını (1,25x) varsayar. Harness bugün `cache_control` göndermediği için sayaçlar büyük olasılıkla 0 gelir.
- `-p` modunda tur hatayla biterse çıkış kodu sıfır değildir (Harbor bunu ajan hatası sayar). Görevi modelin
  çözememesi hata değildir, çıkış kodu 0'dır ve verifier puanlar.

## Adaptör testleri (Docker gerekmez)

```sh
~/.local/share/uv/tools/harbor/bin/python -B -m unittest discover -s bench/harbor -p "test_*.py" -v
bench/harbor/test_run_seq.sh
```
