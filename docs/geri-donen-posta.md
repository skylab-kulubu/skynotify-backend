# Geri dönen posta (bounce)

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Geri dönen posta ve bastırma listesi (`mail_bounces`, `mail_suppressions`)

Exchange Online dış alıcıyı `RCPT TO`'da reddetmez, postayı alır ve sonra
gönderen kutusuna bir teslim raporu (NDR, RFC 3464) yollar. Bu raporları
okuyan `internal/bounce` (`Process`) bir raporu kuyruk satırına bağlar ve
kaydeder; raporları kutudan okuyucu çeker (`internal/bouncereader`,
`SKYNOTIFY_BOUNCE_READER`, aşağıda; ADR
0073). Okuyucu kapalıyken listeyi dolduran yol relay'in senkron kalıcı
reddidir (aşağıda).

- **Okuyucu** (`SKYNOTIFY_BOUNCE_READER`, varsayılan `off`): her 5 dakikada
  gönderen kutularının (`SKYNOTIFY_BOUNCE_MAILBOXES`) Gelen Kutusu'nu Graph'ın
  delta sorgusuyla okur (`mailFolders/inbox/messages/delta`, yalnız
  `internetMessageId` ve `receivedDateTime`); her yeni öğenin MIME'ını
  (`$value`, en çok 10 MB) bellekte `internal/bounce`'a verir, saklamaz.
  Kimlik gönderen şeritlerinin uygulamasıdır (`GRAPH_*`, `internal/msauth`,
  kapsam Graph); yetki Exchange RBAC for Applications `Application Mail.Read`,
  yalnız gönderen kutularına: okuyucu kutuda hiçbir şeyi silemez ya da
  taşıyamaz (raporları kutunun saklama etiketi 30 günde siler). Birden çok
  replikada aynı anda tek süreç okur (Postgres advisory lock). Okuyucu açıkken
  SMTP postası, relay EHLO'da `DSN` ilan ediyorsa, `RET=HDRS NOTIFY=FAILURE`
  ister: uzak sunucu postanın yalnız başlıklarını ve yalnız reddi bildirir
  (`NOTIFY=SUCCESS` hiç istenmez).

  | Değişken | Değer |
  |---|---|
  | `SKYNOTIFY_BOUNCE_READER` | `off` (ya da boş, varsayılan): hiçbir kutu okunmaz, başka değişken okunmaz. `dry-run`: okur, her raporun ne yapacağını sayar (`bounce.Evaluate`: aynı sorgular, geri alınan işlem), ret ve bastırma yazmaz. `on`: kaydeder ve bastırır. Başka değer açılışı durdurur |
  | `SKYNOTIFY_BOUNCE_MAILBOXES` | `dry-run`/`on` için zorunlu: gönderen kutuları, virgülle ayrılmış yalın adresler (ör. `hesap@bildirim.yildizskylab.com,bilgi@bildirim.yildizskylab.com,skylab@duyuru.yildizskylab.com`); en çok 10. Her gönderen kutusu `SKYNOTIFY_BOUNCE_MAILBOXES`'ta olmalı: listede olmayanın raporu okunmaz, onun gönderimlerinin sayısı yine de biliniyor sayılır |
  | `GRAPH_TENANT_ID`, `GRAPH_CLIENT_ID`, `GRAPH_CLIENT_KEY`, `GRAPH_CLIENT_CERT` | `dry-run`/`on` için zorunlu; gönderen şeritlerininkiyle aynı değerler |

  Okuyucunun kutudaki yeri (delta bağlantısı) ve sayıları
  `mail_bounce_reader_state`'te kutu ve kip başına durur; `dry-run`'ın yeri
  ayrıdır, yani `on`'a geçince Gelen Kutusu baştan okunur ve dry-run'ın
  saydığı raporlar kaydedilir. Yarıda kalan okuma (Graph hatası, 401, 429)
  delta bağlantısını ve son okuma zamanını (`last_read_at`) ilerletmez; sonraki okuma aynı yerden başlar, daha önce
  kaydedilen rapor `tekrar` sayılır. Okunamayan rapor (bozuk MIME, 10 MB'tan
  büyük) sayılır ve geçilir. Graph'ın bağlantısı Graph'tan başka bir yere
  gidiyorsa okuma durur (token oraya gitmez). Her okuma
  `bounce reader: read the mailbox` satırına kutu ve sayıları yazar
  (`kalici`, `yumusak`, `gecikme`, `eslesmedi`, `dsn_degil`, `alici_farkli`,
  `tekrar`, `diger`, `okunamadi`); adres ve rapor metni yazılmaz. Açılış
  satırı `bounce reader (SKYNOTIFY_BOUNCE_READER, SKYNOTIFY_BOUNCE_MAILBOXES)`.
- **Bounce oranı** (`GET /v1/suppressions/bounces?days=7`,
  `skynotify:suppressions:manage`; giriş akışının "bounce %5'i aşarsa"
  eşiği için): son `days` günde (1–90) gönderilen e-postalardan kaçının
  sonradan kalıcı (`hard`), yumuşak (`soft`) ya da gecikme (`delay`) raporu
  aldığı ve `hard_rate = hard / sent`; `reader` her kutunun son okuması,
  hatası (Graph'ın durumu ve kodu) ve sayılarıdır, delta bağlantısı olmadan.
- **Tekrarlayan yumuşak ret** (`GET /v1/suppressions/soft-bounces`,
  `skynotify:suppressions:manage`; [ADR 0073](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0073-skymail-reads-bounces-from-its-own-sender-mailboxes-and-one-permanent-failure-suppresses.md)): son 30 günde 3 ya da daha çok postası yumuşak retle dönen
  adresler, son ret önce, sayfalı (`_start`, `_end`, en çok 100; `q` adres
  parçası; `X-Total-Count`). Satır: adres, posta sayısı (aynı postaya gelen
  iki rapor bir sayılır), son ret zamanı ve son retin kodları
  (`5.2.2`, `5.4.1 AS(…)`), metin yok. Yumuşak ret bastırmaz, bu adreslere
  posta gitmeye devam eder; panel onları işaretler. Zaten bastırılmış adres,
  başka adresi adlandıran rapor ve hesap silmenin adresini boşalttığı posta
  sayılmaz. Pencere ve eşik sabittir.

- **Ayrıştırma** (`internal/dsn`, yalnız stdlib): üst tür `multipart/report;
  report-type=delivery-status` olmalı; yalnız `message/delivery-status`
  bölümü ve geri dönen postanın başlıkları okunur. Konu, insan metni ve HTML
  hiç okunmaz (Exchange bunları dile göre yazar). Düz metin bounce ve
  otomatik yanıt `dsn_degil` sayılır. `Diagnostic-Code`'dan yalnız yanıt kodu,
  ek kod ve Exchange'in `AS(…)` belirteci alınır, metin saklanmaz.
- **Eşleme** (beşi birden; sahte rapora karşı): geri dönen başlıklardaki
  `Message-ID`, o değilse `X-SkyNotify-Queue-Id` (Graph'la giden posta;
  Gönderen şeritleri) (geri dönen başlık yoksa raporun `In-Reply-To`'su, sonra
  `References`) `<kuyruk id@SMTP_FQDN>` olmalı; satır var, `email`, `sent` ve rapor
  `sent_at`'ten sonra gelmiş olmalı (iki saat arasındaki fark için 2 dakika
  pay); rapor satırın adresini (`Final-Recipient` ya da `Original-Recipient`)
  adlandırmalı; rapor daha önce kaydedilmemiş olmalı (kimliğinin SHA-256'sı
  tekil). Kuyruk id'si rastgele UUID olduğu için dışarıdan atılan bir rapor
  satırın id'sini ve alıcısını birlikte bilmeden bir şey bastıramaz. Başka bir
  adresi adlandıran rapor (yönlendirme, takma ad) kaydedilir
  (`recipient_matched = false`), bastırmaz.
- **Sınıf**: `Action: failed` ve ek kod 5.1.0–5.1.6 ya da 5.1.10 (SMTP
  yolundaki kalıcı retle aynı liste) ya da `5.4.1` + `AS(201806281)`
  (Exchange'in Directory-Based Edge Blocking'i: alıcı yok) **kalıcıdır**:
  adres tek seferde `mail_suppressions`'a girer. Öteki her ret (5.2.x dolu
  kutu, 5.7.x politika, 4.x.x süre aşımı) yumuşaktır, `delayed` gecikmedir:
  ikisi de yalnız `mail_bounces`'a yazılır. Kendiliğinden düşme yoktur.
  Sınıf yalnız bastırmayı belirler. **Ulaşmadı** sayımı daha geniştir:
  satırın kendi adresini adlandıran her kesin ret (`Action: failed`,
  yumuşağı da) ulaşmamış sayılır, gecikme sayılmaz.
- **Kayıt**: `mail_bounces` kuyruk satırına bağlıdır (`ON DELETE CASCADE`),
  adres ve metin tutmaz: tür, `Action`, ek kod, SMTP kodu, `AS` belirteci,
  zaman, rapor kimliğinin SHA-256'sı. Bir yıl saklanır (içerik süpürmesi her
  5 dakikada eskileri siler). `mail_suppressions` küçük harfli adres (anahtar),
  biliniyorsa `recipient_sub`, kaynak (`dsn` ya da `smtp`), kod, ilk/son
  görülme, sayı ve son kuyruk satırıdır. Adres satırın kendi adresidir,
  raporunki değil.
- **Hesap silme**: kişinin bastırılmış adresleri (adresle, `sub`'la ya da son
  reddedilen postası kişinin olanla) silinir, sayaç `suppressions_deleted`.
  Bounce satırı kişinin temizlenen kuyruk satırıyla kalır, adres tutmaz.
  Kayıt satırı kilitleyerek (`FOR SHARE`) yazar: silme ile aynı anda gelen
  rapor ya onu bekler ve satırı boş bulur ya da silme onu bekler ve yazdığı
  bastırmayı siler.
- **Senkron ret**: relay'in adrese özgü kalıcı reddi (`smtp_rejected`,
  Kanallar tablosu) satırı `failed` yazdıktan sonra adresi de bastırır
  (`source = smtp`, kod `RCPT TO 550 5.1.1` biçiminde) ve `mail_bounces`'a
  `smtp` kaydı düşer. Geçici retler (`smtp_deferred`) bastırmaz.
- **Kuyruğa alırken**: bastırılmış adresteki alıcı (büyük/küçük harf ve baştaki
  boşluk fark etmez) `failed` yazılır, `error = suppressed: <kaynak> <kod>`
  (ör. `suppressed: dsn 5.1.10`), deneme 0; relay'e ve bütçeye gitmez,
  gönderimin öteki alıcıları kuyruğa girer. Ayrılmış alan adı gibi atlanmış
  sayılır: gönderimin durumunu "Başarısız" yapmaz (`mail_task_status()`,
  `20261021090100`); bütün alıcıları atlanan gönderim (bastırılmış adrese tek
  posta) "Başarısız"dır. Tek posta (`/single`) reddedilmez, kabul edilir.
- **Muafiyet (yalnız hesap postaları)**: şablon anahtarı `keycloak.*` ya da
  `account.*` olan **ve** sistem şablonu (`system = true`, Template seed'inki)
  olan gönderim (giriş/kayıt kodu, e-posta doğrulama, şifre sıfırlama)
  bastırılmış adrese yine gider; anahtar tek başına yetmez (önekler ayrılmış
  değil, sistem olmayan bir `account.x` şablonu bastırılır); sistem işaretini
  de yalnız `skynotify:templates:system` (seed'in servis hesabı) koyar ya da
  kaldırır, `skynotify:templates:write` yetmez (bkz. Keycloak); satır `suppressed_but_sent = true`,
  bastırma satırı `exempt_flagged_at` alır. Forms, Mail onayı, listeler ve
  öteki her şey bastırılır. Muafiyet şeritle değil anahtarla: sistem
  şeridinde Forms ve Mail onayı bildirimleri de var.
- **Sayılar**: `GET /v1/mail_tasks` ve `/{id}` `recipient_counts`'ta
  `suppressed` (kuyruğa alırken bastırılan, `failed` içinde de),
  `suppressed_but_sent`, `undelivered` (posta kesin ulaşmadı: gönderirken
  reddedildi ya da sonradan kesin ret raporu geldi; dolu kutu, politika reddi
  ve süre aşımı dahil, gecikme hariç) ve `refused` (gönderirken
  reddedilenler; `failed` ve `undelivered` içinde de) döner. `undelivered`
  yalnız okuyucu raporları kaydederken bilinir; bilinmiyorsa `0` değil
  `null`'dır. Karar her kutunun son **başarılı** okumasından çıkar
  (`last_read_at`; başarısız yoklama yalnız `last_polled_at`'i ilerletir):
  - Gönderim hangi kutuya rapor döneceğini taşımaz; ayarlı kutuların
    (`SKYNOTIFY_BOUNCE_MAILBOXES`) en eski okunanı ve kaydı en geç başlayanı
    belirler. Hiç okunamayan kutu varken sayı bilinmez.
  - Kayıt ilk başarılı okumadan 30 gün önce başlar (`records_since`; kutu
    raporu 30 gün tutar, ilk okuma hepsini okur). Daha önceki gönderim
    `null`'dır. Sonradan eklenen kutu kendi başlangıcını getirir.
  - Bir günden uzun süredir okunmayan kutu durmuş sayılır (tek tük hata
    sayıları etkilemez): son postası, son okumadan en az bir gün önce giden
    gönderimler bilinir, ötekiler `null`'dır. 30 gün dolmadan yeniden okunursa aradaki
    raporlar da alınır; daha geç okunursa kayıt baştan başlar ve ondan
    önceki gönderimler `null` olur.
  - 1 yıldan eski gönderim `null`'dır (kayıtlar silinir).

  `refused` okuyucuya bağlı
  değildir; yalnız 21 Ekim 2026'dan önceki (kayıt o gün başladı) ve 1
  yıldan eski gönderimde `null`'dır. Hiç postası çıkmamış gönderimde
  oluşturulma zamanına bakılır. `GET
  /v1/mail_tasks/{id}/queue` her satırda `suppressed_but_sent`,
  `undelivered` ve ulaşmama nedenini (`undelivered_reason`) döner:
  `no_address` (kalıcı sınıf: adres yok), `mailbox_full` (x.2.2),
  `mailbox_disabled` (5.2.1), `unreachable` (x.4.x: alıcının sunucusuna
  ulaşılamadı; 5.4.1 hariç) ya da `refused` (öteki her ret). Neden yalnız
  gösterilir (`dsn.FailureReason`), hiçbir gönderim kararına girmez. Tek posta
  ve alıcıların CSV dosyası da nedeni söyler; aynı sayım kuralı kişi
  geçmişinde, onay ve haber sonuçlarında ve gönderim raporunda da geçerlidir.
- **Operatör uçları** (`skynotify:suppressions:manage`, `skynotify` istemci
  rolü, gruba verilir): `GET /v1/suppressions?reason=&q=&_start=&_end=` (en
  yeni önce, `q` adresin bir parçası, sayfa en çok 100, `X-Total-Count`)
  ve `DELETE /v1/suppressions/{id}` (`204`; yoksa `404`). Liste bastırma
  listesiyle [çıkış kaydını](amac-riza-ve-cikis.md#tek-tık-çıkış-ucu-skynotify_unsubscribe_link-mail_unsubscribes)
  birlikte döner: her satırda `reason` (`bounce` | `unsubscribed`) ve `stream`
  (`all` | `duyuru`); `?reason=` biriyle süzer; liste
  `skynotify:unsubscribes:reactivate` ile de okunur. Satır listenin opak
  `id`'siyle adlandırılır, adres hiçbir URL'de olmaz (hata logu yolu yazar).
  `DELETE` yalnız bounce satırını kaldırır; çıkış satırında
  `409 suppression.use_reactivate` döner. Kaldırma
  `mail_suppression_removals`'a kim, ne zaman, kaynak, kod, sayı ve ilk
  görülme olarak yazılır; adres yazılmaz. Bu kaldırma kaydı, geri alma kaydı
  gibi, yazılmasından 3 yıl sonra içerik süpürücüsünce silinir (süre
  sabit, env yok). Kaldırılan adrese yeniden gönderilir.
  Kendiliğinden düşme yoktur.
- **Kişi ucu** (`GET /v1/me/email-delivery`, rol yok; kutu ile aynı zincir:
  token `aud`'unda `skynotify`, kişi token'ı, erişim kapısı): kişi kendi
  adreslerinden hangisine posta ulaşmadığını kendi token'ıyla okur. Yalnız
  `recipient_sub` = token `sub`'ı olan satırlar ve adresi token'ın kişiye ait
  adreslerinden biri olan satırlar döner: token'ın `email`'i (yalnız `email_verified`
  `true` ise; claim yoksa kullanılmaz, `/v1` gibi) ve `school_email`;
  küçük harf + kırpma ile karşılaştırılır, her adres bir kez. Parametre
  almaz; başka adres ya da kişi sorgulanamaz. Yanıt
  `{"undeliverable":[{"address","since"}]}` (`since` = ilk bastırılma, UTC),
  `Cache-Control: no-store`; kaynak, kod ve kimlik dönmez. Log yalnız istek
  kimliğini ve sayıyı yazar. Hesap Merkezi e-posta sayfasındaki "Bu adrese
  posta ulaşmıyor." uyarısı buradan okunur. Kişi bastırmayı kaldıramaz
  (yalnız operatör).
- **Loglar**: adres ve rapor metni yazılmaz; kuyruk id'si, kaynak ve kod
  yazılır.
