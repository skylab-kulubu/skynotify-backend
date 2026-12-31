# Gönderim motoru: kuyruk, kanal, şerit, bütçe ve görev işlemleri

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Mail göndericisi (`MAIL_SENDER`)

`MAIL_SENDER` `on` (varsayılan, yoksa da açık) ya da `paused` olur; başka bir
değer başlatmayı durdurur. `paused` iken mail kuyruğa yazılır ama gönderilmez:
dağıtıcı ve işçiler başlamaz, açılışta bir uyarı logu çıkar, API ve `/ready`
normal çalışır. `GET /v1/mail_tasks/summary` `sender_paused: true` döner.
Zamanı gelen zamanlanmış gönderim yine tetiklenir ve kuyrukta bekler
([`docs/zamanlanmis-gonderim.md`](zamanlanmis-gonderim.md)).
Yedekten geri yükleme bu değerle başlar. Sonra dump'ın getirdiği kuyruk
göndermeden kapatılır: `skynotify-backend queue-close-restored --before <RFC3339>`
önce kuru çalışır, `--apply` ile geri yükleme anından önceki `pending` ve
`processing` satırları `failed` (`restore: gönderilmedi`) yapar. `--apply`
yalnız `MAIL_SENDER=paused` iken çalışır. Prosedür ve `docker exec` satırları:
[`docs/data-lifecycle.md`](data-lifecycle.md#backup-and-restore).

## Kanallar (`mail_queue.channel`, `mail_queue.recipient_sub`)

Bir kuyruk satırı bir kişiye bir kanaldan bir teslimdir. Motor (kira, deneme,
şerit, bütçe) kanaldan bağımsızdır: işçi aldığı satırı satırın kanalının
göndericisine verir (`internal/mailer/channel.go`, `ChannelSender`). Her işçi
açılışta her kanalın kendi göndericisini kurar; e-postada bu işçinin SMTP
istemcisidir (go-mail, STARTTLS zorunlu, `Message-ID`, gönderim başına 1
dakika); hangi kutudan ve nasıl gideceğini gönderen şeridi seçer (aşağıda,
"Gönderen şeritleri"). Göndericinin hatası sonucu söyler: hata yok gönderildi, kalıcı hata
hemen düşer (`failed`), ötekiler yeniden denenir (en çok 5 deneme; 30 sn,
1, 2, 4 dakika arayla).

E-postada kalıcı hata yalnız alıcının adresine özgü olandır: go-mail'in
ayrıştıramadığı adres ve relay'in adresi reddi. Gönderene, hesaba, kiracıya ya
da relay politikasına ilişkin bir 5xx (kota, gönderen reddi, relay erişim
reddi) bütün toplu gönderimi bir anda düşürmesin diye geçici sayılır (`internal/mailer/smtp_refusal.go`):

| Yanıt | Adım | Sonuç |
|---|---|---|
| 5xx, ek kod 5.1.0–5.1.6 ya da 5.1.10 (alıcı adresinin durumu; 5.1.10 Exchange Online'da `RecipientNotFound`) | `RCPT TO`, `DATA` sonu | kalıcı (`failed`, ilk denemede) |
| ek kodsuz 550 / 551 / 553 | `RCPT TO` | kalıcı |
| 5xx, ek kod 5.1.7 / 5.1.8 (gönderen adresi ve sistemi; Postfix bunu `RCPT TO`'da verir, Exchange Online engelli hesaba 5.1.8 verir), 5.1.9, 5.1.90 (Exchange Online günlük alıcı sınırı) ve listede olmayan başka 5.1.x | `RCPT TO`, `DATA` sonu | geçici |
| 5xx, ek kod 5.2.x / 5.3.x / 5.7.x (ör. relay erişim reddi) ya da 5.1.x dışı başka sınıf | `RCPT TO`, `DATA` sonu | geçici |
| ek kodsuz başka 5xx (ör. 554, 501) | `RCPT TO`, `DATA` sonu | geçici |
| 5xx (ör. `554 5.2.0` SubmissionQuotaExceeded, 5.7.x gönderen reddi) | `MAIL FROM` | geçici |
| 4xx (greylisting, dolu kutu, kısma) | her adım | geçici |
| yanıtsız hata (bağlantı kopması, 1 dakikalık sınır) | posta bütünüyle verilmeden | geçici |
| yanıtsız hata, posta bütünüyle verildikten sonra (Graph'ta istek tam gitti) | `DATA` sonu | toplu şeritte belirsiz (`uncertain`, yeniden denenmez), sistem şeridinde geçici ([ayrıntı](delivery-failures.md#a-lost-answer)) |

Geçici hata en çok 5 denemeye kadar yeniden denenir, sonra `failed` olur.
Satırın `error`'ı yalnız adım ve kodlardır, ör. `smtp_rejected: RCPT TO 550
5.1.1` (kalıcı) ya da `smtp_deferred: MAIL FROM 554 5.2.0` (geçici). Relay'in
metni yazılmaz, çünkü adresi tekrarlayabilir; bu hata hem loglanır hem
gönderimin sayfasında görünür. Bir alıcının kalıcı reddi öteki alıcıları
beklemez, bütçeden de yalnız o tek denemeyi yer. Kalıcı ret adresi bastırma
listesine de alır: aynı adrese sonraki gönderim relay'e gitmez (Geri dönen
posta ve bastırma listesi).

RFC 2606/6761'in ayrılmış alan adlarındaki alıcı (`example.com`, `example.net`,
`example.org` ve altları; `.example`, `.test`, `.invalid`, `.localhost`;
sandbox'taki seed hesapları gibi) gönderim kuyruğa alınırken `failed` yazılır
(`reserved_domain: …`, deneme 0). Relay'e hiç gitmez, bütçeye sayılmaz.
Gönderimin öteki alıcıları kuyruğa girer. Bu alıcı atlanmış sayılır,
gönderimin durumunu "Başarısız" yapmaz: gönderim öteki alıcıları neyse onu
gösterir (`mail_task_status()`, `20261020150000`). Bütün alıcıları atlanan
gönderimin `status`'u `failed`'dir (hiçbir posta gitmedi), ama listede ve
sayaçlarda sorunlular arasında değil, kendi süzgecinde (`status=skipped`) ve
`send_counts.skipped`'te durur (`mail_task_list_status()`). Hiç posta çıkmadan
iptal edilen `cancelled`, kutuya yazılan `sent` altında durur. Alıcı sayımlarında satır yine
`failed` sayılır; `recipient_counts.skipped` ve `reserved` kaçının atlandığını söyler. Tek posta (`/single`) da reddedilmez,
kabul edilir ve alıcısı `failed` olur. Bu kuralı `main.go`
(`WithReservedDomainsRefused`) açar. Testler sahte relay ile `example.com`'a
gönderdiği için kural varsayılan olarak kapalıdır.

Kuyruktaki tek kanal `email`'dir: `recipient_email` kanalın adresidir
(uygulama içi kutu kuyruğa girmez, öğesini bildirimin işleminde yazar;
[`docs/inbox.md`](inbox.md)). Var olan ve
eski imajın yazdığı satırlar varsayılanla `email` olur; `CHECK` başka kanalı
reddeder, yeni bir kanal kendi migration'ında eklenir. Bu sürecin göndericisi
olmayan bir kanalın satırı (daha yeni bir imajın yazdığı, geri dönülmüşse)
kalıcı hatayla düşer, işçi sıradakine geçer.

`recipient_sub` alıcının Keycloak `sub`'ıdır, gönderim biliyorsa: Keycloak
grubuna (doğrudan ya da onaylı) gönderimde her üyenin id'si. Yalnız adres
bilinen gönderimlerde (liste, adla yazılan kişiler, `POST /mail_tasks/single`)
boştur. Hesap silme kişinin satırlarını adresleriyle ve `sub`'ıyla bulur;
silinen satırda `recipient_sub` da boşalır. `person_sub` başkadır: form
yanıtlayanının adresinin hangi hesabın olduğudur, posta giderken core'un
söylediği haliyle yazılır ve kişiye gönderim başına tek posta bırakır
([amac-riza-ve-cikis.md](amac-riza-ve-cikis.md)). `GET /v1/mail_tasks/{id}/queue`
her satırın `channel`'ını döner.

## Gönderen şeritleri (`SKYNOTIFY_SEND_HESAP`, `SKYNOTIFY_SEND_BILGI`, `SKYNOTIFY_SEND_DUYURU`, `SKYNOTIFY_LIST_UNSUBSCRIBE`)

Her posta türüne göre üç paylaşılan kutudan birinden çıkar Kural `internal/mailer/lanes.go`
`LaneOf`'tadır, gönderimin şablonuna, gönderimin **amacına**
(`mail_tasks.purpose`, [ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md); aşağıda "Gönderim amacı ve
kategori") ve satırın şeridine bakar. Amaç yalnız `SKYNOTIFY_MAIL_PURPOSE=on`
iken okunur; kapalıyken ve amacı olmayan eski satırda kural bugünkü gibidir
(toplu şerit `duyuru`, sistem şeridi `bilgi`):

| Şerit | Ne | Kural | Kararlaştırılan yol |
|---|---|---|---|
| `hesap` | giriş/kayıt kodu, e-posta doğrulama, şifre sıfırlama | şablon **sistem** şablonu ve anahtarı `keycloak.*` ya da `account.*` (`AccountMail`, bastırma muafiyetiyle aynı kural); amacı ve öncelik şeridi ne olursa olsun | `graph` |
| `duyuru` | operatörün kitleye postası (duyuru akışı) | amaç `duyuru`: liste, Keycloak grubu ve varsayılan olarak Forms yanıtlayanları, onaylı gönderim, takipli tekil posta; amacı yoksa toplu şerit (`priority = 0`), toplu bildirim türü dahil | `xoauth2` |
| `bilgi` | geri kalan işlem postası (işlem akışı) | amaç `islem`: servisin tekil postası, operatörün beyanla işlem dediği posta (toplu öncelikte beklese de); amacı yoksa sistem şeridi (`priority = 1`): Forms onayı, Mail onayı bildirimi, etkinlik ve öteki sistem bildirimleri | `graph` |

Kuyruk önceliği akıştan ayrıdır: operatörün işlem amaçlı Forms ya da onaylı
gönderimi toplu öncelikte (bütçenin toplu payında) bekler ama `bilgi@`'dan,
başlıksız çıkar; duyuru amaçlı her gönderim toplu öncelikte kuyruğa girer.

Her şeridin kendi anahtarı vardır; üçü de varsayılan olarak `off`'tur:

| Değer | Nasıl gider |
|---|---|
| `off` (ya da boş) | bugünkü gibi: `SMTP_FROM`'dan, `SMTP_USER`/`SMTP_PASS` ile SMTP AUTH (LOGIN, `SMTP_PLAIN=true` ise PLAIN). Gönderimin şablonu okunmaz, `X-SkyNotify-Queue-Id` yazılmaz |
| `graph` | Microsoft Graph `POST /users/{kutu}/sendMail`, `saveToSentItems: false`: kutunun Gönderilmiş Öğeler'ine kopya düşmez |
| `xoauth2` | `SMTP_HOST:SMTP_PORT` (`smtp.office365.com:587`, STARTTLS), `AUTH XOAUTH2` kutu adına, uygulamanın token'ıyla. Exchange kopyayı Gönderilmiş Öğeler'e koyar (duyuru kutusunda MRM 1 gün) |

Başka bir değer açılışı durdurur. Şerit açıkken:

- `SKYNOTIFY_FROM_<ŞERİT>` zorunlu: görünen ad ve kutu, ör.
  `SKY LAB Hesap <hesap@bildirim.yildizskylab.com>`. Graph'ta `from` bu
  kutudur (gönderim de bu kutunun adına yapılır), SMTP'de `From` ve zarf
  göndericisi.
- Uygulamanın (Entra `skynotify-posta`, yalnız sertifika) kimliği zorunlu:
  `GRAPH_TENANT_ID`, `GRAPH_CLIENT_ID`, `GRAPH_CLIENT_KEY` (özel anahtar,
  PKCS#8 PEM'in tek satır base64'ü; OpenBao'da) ve
  `GRAPH_CLIENT_CERT` (açık sertifika; PEM ya da `.cer`'in base64'ü, sır değil).
  Açılışta anahtarın sertifikaya ait olduğu denetlenir; bozuk ya da eksik değer
  açılışı durdurur, hata değeri yazmaz. Bu paket (`internal/msauth`) NDR
  okuyucusuyla ortaktır.
- Token: client credentials, sertifikalı client assertion (RFC 7523): PS256 +
  `x5t#S256`; token ucu reddederse RS256 + `x5t`. Kapsam Graph için
  `https://graph.microsoft.com/.default`, XOAUTH2 için
  `https://outlook.office365.com/.default`. Token kapsam başına bütün işçilerce
  paylaşılır, süresi bitmeden 5 dakika önce yenilenir (yanıtta `expires_in`
  yoksa 10 dakikalık sayılır). Yenileme sürerken öteki işçiler beklemez,
  eski token'ı alır; yenileme başarısızsa 30 saniye yeniden denenmez, eski
  token son 30 saniyesine kadar kullanılır. XOAUTH2'de token beklemesi de
  Graph'taki gibi gönderim bütçesiyle (1 dakika) sınırlıdır. Graph 401 ya da
  başarısız SMTP AUTH token'ı düşürür, sonraki deneme yenisini alır. Token, anahtar ve token ucunun
  açıklama metni hiçbir yere yazılmaz; hata yalnız HTTP durumu, OAuth kodu ve
  AADSTS numaralarıdır.
- Açılış logu her şeridin yolunu ve kutusunu, Reply-To'yu, sertifikanın
  `x5t#S256`'sını ve bitişini yazar; bitişe 30 günden az kaldıysa ya da
  sertifikanın süresi geçtiyse uyarır (açılışı durdurmaz: kapalı şeritler
  etkilenmesin).

`SMTP_REPLY_TO` (isteğe bağlı, ör. `info@yildizskylab.com`) her postaya,
kapalı şeritlerinkine de, `Reply-To` koyar; yoksa `Reply-To` yazılmaz.

**Bounce eşlemesi.** Şeritler her postaya `X-SkyNotify-Queue-Id:
<kuyruk id@SMTP_FQDN>` yazar (`Message-ID` ile aynı değer). Graph `sendMail`
`202` döner, gövdesi yoktur: postanın kimliğini ya da `Message-ID`'sini
vermez. `internetMessageId` yalnız taslakta yazılabilir, taslak gönderilince
Gönderilmiş Öğeler'e düşer; bu yüzden Graph'la giden postanın `Message-ID`'si
Exchange'in kendisinindir. NDR geri dönen başlıkları ekler; `internal/dsn`
önce onların `Message-ID`'sine, sonra `X-SkyNotify-Queue-Id`'sine bakar
(aynı `<uuid@SMTP_FQDN>` kuralı). Graph yanıtının `request-id`'si satırın
kimliğiyle debug loguna yazılır (Microsoft desteği için); istek
`client-request-id` olarak satırın kimliğini taşır.

**Graph'ın yanıtı** (`internal/mailer/graph.go`): her `2xx` gönderildi
sayılır (Graph `202` döner; başka bir `2xx`'i yeniden denemek postayı iki kez
gönderirdi). SMTP'deki gibi yalnız alıcıya özgü ret kalıcıdır: `400 ErrorInvalidRecipients` (adres Exchange'in
gönderebileceği bir adres değil; hiçbir şey gitmediği için bastırılmaz) ve
`413` (posta istek sınırını aşıyor; 4 MB'ı aşan istek Graph'a hiç
gönderilmez, aynı kalıcı hatayla düşer) satırı hemen düşürür. Öteki her yanıt
(`401`, `403` ör. Mail.Send henüz verilmemiş ya da RBAC kapsamı yayılıyor,
`404`, başka `400`, `429`, `5xx`) yeniden denenir; `429`/`503`'ün `Retry-After`'ı
beklenir (en çok 1 saat; ilk denemelerin 30 sn'si yerine). Satırın hatası yalnız
durum ve koddur, ör. `graph_rejected: 400 ErrorInvalidRecipients`,
`graph_deferred: 429 ApplicationThrottled retry-after 30s`; Graph'ın mesaj
metni adresi tekrarlayabildiği için yazılmaz.

**JSON gövde.** Graph'ın JSON postasında tek gövde vardır: HTML'i olan posta
HTML gider (düz metin alternatifini Exchange kendisi üretir), olmayan düz
metin. Tek istisna sorun bildirimi yanıtıdır (`app.problem-answered`): HTML'li
isteği 4.000.000 baytı aşarsa yanıtın tamamı düz metin olarak gider. Takip pikseli ve bağlantıları SMTP'deki gibi yerleştirilir. HTML
JSON'da kaçırılmaz (`<` olduğu gibi). Exchange `from`'un görünen adını
kutunun dizindeki adıyla ezebilir: kutuların `DisplayName`'i
`SKYNOTIFY_FROM_*` adlarıyla aynı tutulur.

**Tek tık çıkış (`SKYNOTIFY_LIST_UNSUBSCRIBE`, RFC 8058).** Çıkış bağlantısı core'undur: tercih core'da
(`communication_preferences`, ekranı Hesap Merkezi'nde), belirteci core imzalar
(`GET|POST /v1/communication-preferences/unsubscribe?t=…`; GET yalnız sayfa,
POST `List-Unsubscribe=One-Click` bağlantının kategorilerini kapatır). SkyNotify
anahtarı tutmaz, kendi tercih kaydı yoktur; core'un verdiği bağlantıyı satırda
(`mail_queue.list_unsubscribe_url`) taşır. Bağlantı iki yoldan gelir:
`POST /v1/notifications` alıcısının `unsubscribe_url`'i (yalnız isteğe bağlı
ve `bulk` şeritli türde; [`docs/notifications.md`](notifications.md)) ve
`SKYNOTIFY_BULK_PREFERENCE=on` iken liste, grup, Forms, kişi ve onaylı duyuru
gönderiminde core'un `recipients:resolve` cevabı ("Toplu postada tercih");
hesabı olmayan adres SkyNotify'ın kendi bağlantısını alır. Bayrak kapalıyken bu
gönderimlerin satırında bağlantı yoktur.

| `SKYNOTIFY_LIST_UNSUBSCRIBE` | |
|---|---|
| `off` (ya da boş, varsayılan) | hiçbir postada başlık yok; her şey bugünkü gibi |
| `on` | şeridi `duyuru` olan, duyuru kutusundan (`graph` ya da `xoauth2`) giden ve satırında bağlantı olan posta `List-Unsubscribe: <bağlantı>` ve `List-Unsubscribe-Post: List-Unsubscribe=One-Click` taşır |

Başka değer açılışı durdurur; açılış logu `list_unsubscribe` alanını yazar,
duyuru şeridi `off` iken `on` ise uyarır. `hesap` ve `bilgi` hiçbir zaman
başlık yazmaz, `off` yolu (eski `SMTP_FROM`) da yazmaz.

- **Graph'ta MIME.** Graph JSON'u yalnız `X-` önekli başlık taşır. Bağlantılı
  duyuru postası aynı `sendMail`'e MIME olarak gider: SMTP yolunun kurduğu
  ileti (Reply-To, `Message-ID`, `X-SkyNotify-Queue-Id`, düz metin ve HTML),
  base64, `Content-Type: text/plain`; 4 MB sınırı kodlanmış gövdeye uygulanır.
  MIME'da `saveToSentItems` yoktur: Exchange kopyayı Gönderilmiş Öğeler'e
  koyar (duyuru kutusunda MRM 1 gün). Bağlantısız posta bugünkü gibi JSON,
  kopyasız gider.
- **Başlık güvenliği.** Bağlantı mutlak `https` adresi, host'lu, kullanıcısız,
  en çok 960 karakter (başlık tek satır yazılır, RFC 5322 998), yalnız
  görünür ASCII; `<`, `>`, virgül ve tırnak yok. Veritabanı denetimi
  `https://` ve uzunluğu ayrıca tutar; kuralı tutmayan eski bir satır
  başlıksız gider.
- **Gövdede bağlantı.** Kişinin bağlantısı şablona `.UnsubscribeUrl` olarak
  girer (`.Email`, `.FullName` gibi; gönderimin aynı adlı değişkenini ezer).
  Kişinin bağlantısı yoksa değişken boştur; gönderimin verdiği değer
  kullanılmaz.
- **Saklama.** Bağlantı API'de hiç sunulmaz (`json:"-"`); satırın kişisel
  içeriğiyle birlikte boşaltılır (saklama süresi) ve hesap silmede satırla
  gider.
- **DKIM.** RFC 8058 iki başlığın DKIM imzasında (`h=`) olmasını ister.
  Exchange Online'ın MIME `sendMail`'de bunları imzaya alıp almadığı
  belgelenmemiştir; açılışta gelen postanın `DKIM-Signature: h=` satırı okunur.

Gönderim bütçesi (`SKYNOTIFY_RATE_PER_MINUTE`) şeritlerden bağımsız, hepsi için
ortaktır; Exchange'in dakikada 30 ileti sınırı kutu başınadır.

## Grubun atlanan üyeleri

Keycloak grubuna giden posta (`POST /v1/mail_tasks`, zamanlanmış gönderim,
onaylı gönderim, ekip postası) hesabı kapalı, e-posta adresi olmayan ya da adresi doğrulanmamış üyeye
gitmez. Kutuya da giden gönderimde ([inbox.md](inbox.md#elle-gönderim-manual_inbox_channel)) kapalı ve doğrulanmamış üye
kutudan da düşer; adresi olmayan üye öğesini alır, atlanmış sayılmaz.
Atlanan üyelere kuyrukta satır açılmaz; kaç kişi oldukları yanıtın
`group_skipped` alanındadır: `disabled`, `no_email`, `unverified`. Bir üye bir
kez, bu sıradaki ilk nedeniyle sayılır; ad ve adres yazılmaz.

- Alan şu yanıtlarda var: `POST /v1/mail_tasks`, `POST /v1/mail_tasks/skip-count`,
  `GET /v1/mail_approvals/{id}` ve `GET /v1/me/team_audiences`. Alıcı sayıları
  (`recipients`, `recipient_count`) ve `GET /v1/mailing_lists/{id}/recipients`
  atlananları içermez. İç listede ve kişilere gönderimde alan yoktur.
- Sayı okunduğu andaki üyeliğe göredir, gönderimin kaydında tutulmaz: rapor, CSV
  ve gönderimin alıcı sayıları yalnız kuyruk satırlarını sayar. Zamanlanmış
  gönderimde kural gönderim anında uygulanır; sayı yalnız günlüktedir
  (`event=group_skipped`).
- Keycloak'ın üye yanıtı `enabled` ve `emailVerified`'ı her zaman taşır. Alan
  gelmezse üye atlanmaz; yalnız açıkça `false` olan atlanır.
- Gönderilebilecek üyesi kalmayan grup boş grup gibidir: doğrudan gönderim
  `404`, onay `mail_approval.audience_empty`, zamanlanmış gönderim
  `audience_empty`.
- Tekil posta (`POST /v1/mail_tasks/single`: giriş kodu, e-posta doğrulama,
  sertifika) bu kurala girmez; doğrulama postası doğrulanmamış adrese gider.

## Mail kuyruğu kirası (`MAIL_QUEUE_LEASE`)

Dağıtıcı bir kuyruk satırını, kanalı ne olursa olsun, aldığında satır o
sürecin olur: `claimed_by`
süreci (host adı + açılışta seçilen rastgele ek), `claimed_at` alış anını
yazar. Süreç yalnız boş işçisi kadar satır alır. `processing` bir satır ancak
kirası dolunca (`claimed_at` kiradan eski) `pending`'e geri döner: açılışta ve
sonra kiranın beşte birinde bir. Dokploy'un start-first deploy'unda eski görev
o an gönderdiği satırları bitirir, yeni görev onlara dokunmaz (çift e-posta
olmaz). Gönderimin sonucunu (gönderildi, başarısız, yeniden dene) yalnız satırı
tutan süreç yazar; kirası dolmuş ve satırı başkasına geçmiş süreç hiçbir şey
yazmaz, bir uyarı logu bırakır.

`MAIL_QUEUE_LEASE` bir Go süresidir (`10m`, `15m`, `1h`); yoksa `10m`. `5m`'den
kısa, `24h`'ten uzun ya da okunamayan değer açılışı durdurur. Bir SMTP
gönderimi bağlantıdan QUIT'e (karşılama, EHLO, STARTTLS, AUTH, DATA dahil) en
çok 1 dakika sürer: bağlantının deadline'ı go-mail'in kendi deadline'larıyla
uzamaz. Böylece kira her zaman gönderimden uzundur. Ölen bir sürecin satırları
en geç kira + kiranın beşte biri sonra başka süreçle gider. Kira uzatma yoktur:
süreç satırı ancak bir işçi göndermeye hazırken alır. Sonuç yazımı
`claimed_by` ile birlikte `claimed_at`'e de bakar: aynı süreç satırı kirası
dolduktan sonra yeniden almışsa eski talebin sonucu da yazılmaz.

## Öncelik şeritleri (`mail_queue.priority`)

Her kuyruk satırı, kanalından bağımsız, bir şerittedir. `1` sistem şeridi: `POST /mail_tasks/single`
ile gelen tekil postalar (giriş kodu, sertifika, Forms, Mail onayı
bildirimleri). `0` toplu şerit: listeye ve Keycloak grubuna gönderim, onaylı
gönderimler (listeye de kişilere de). Dağıtıcı her turda önce sistem şeridinden
alır. Toplu şerit bir sürecin işçilerinin en çok %70'ini (aşağı yuvarlanır, en
az 1) tutar: 3 işçide 2. Böylece 300 kişilik bir duyuru giderken gelen giriş
kodu boş kalan işçiyle, kuyruğa girdiği andaki uyandırmada gider; hiçbir toplu
gönderimin bitmesini beklemez. Şerit belirtmeden yazılan satır (göçten önceki
satırlar, eski imajın yazdıkları) sistem şeridindedir: bugünkü sıradan daha
geride kalamaz. Çoklu replikada her süreç kendi işçilerini ayrı ayırır.
Kısma ve görev düzeyinde duraklatma: aşağıda "Kısma ve görev düzeyinde işlemler".

Her şeridin bekleyen satırlarının kendi kısmi indeksi var
(`idx_mail_queue_pending_system`, `idx_mail_queue_pending_bulk`): sistem
şeridinin turu yalnız alacağı satırları okur, binlerce toplu satır onu
yavaşlatmaz. Toplu şeridin turu sırayı kurmak için o an zamanı gelmiş toplu
satırların hepsini okur, yalnız aldıklarını kilitler. Bu yüzden süresi bekleyen
satırla artar: CI'daki PostgreSQL 17'de 2.000 satırda 19–29 ms, 10.000 satırda
82–112 ms (`TestTheBulkTakeOverManyDueRows`).

### Bekleyen gönderimler toplu şeridi paylaşır

Toplu şeritte bekleyen gönderimler sırayla birer satır verir. 2.000 kişilik bir
gönderim sürerken 50 kişilik bir gönderim girerse ikisi dakikadaki 17 postayı
yarı yarıya alır: küçük olan yaklaşık 6 dakikada biter, büyük olan durmaz. Tek
gönderim bekliyorsa bütün pay onundur.

- Bir işlemde kuyruğa giren her şey tek gönderim sayılır. Adla yazılan 30 kişiye
  onaylı gönderim `mail_tasks`'ta 30 satırdır ama tek pay alır; birkaç ekibe tek
  istekle giden posta da öyle. Ayıran, `mail_tasks.created_at`'tir. Core'un aynı
  anda gelen her tekil bildirimi ise ayrı bir işlemdir ve ayrı pay alır: toplu
  şeritte bekleyen 100 bildirim 100 paydır.
- Bir gönderimin içinde sıra eskisi gibidir: zamanı önce gelen önce gider.
- Süreç, son satırı hangi gönderimin verdiğini bellekte tutar (`nextBulk`) ve
  sonraki turda ondan eski gönderime geçer, en eskiden sonra en yeniye döner.
  Bütçe doluyken bir tur çoğu zaman tek satır alır; sıra turlar arasında
  sürmezse o tek satırı hep aynı gönderim verirdi.
- Yeni giren gönderim bir sonraki dönüşü bekler, bu yüzden arka arkaya giren
  küçük gönderimler eskisini aç bırakmaz.
- Satırları core'un yanıtını bekleyen gönderim de sırasını kullanmış sayılır;
  ötekileri tutmaz.
- Core'a birlikte sorulan sıradaki satırlar (`GetConsentGateNextRows`,
  `GetPreferenceGateNextRows`) aynı sırayla okunur; üç sorgu birlikte değişir.

## Gönderim bütçesi (`SKYNOTIFY_RATE_PER_MINUTE`, `SKYNOTIFY_DAILY_RECIPIENT_BUDGET`)

Röle sınırları tüm süreçler için birlikte tutulur. Production rölesi
`smtp.office365.com`: Exchange Online'ın genel sınırları dakikada 30 mesaj ve
günde 10.000 alıcı. Varsayılanlar bunların altında kalır.

| Değişken | Varsayılan | Anlamı |
|---|---|---|
| `SKYNOTIFY_RATE_PER_MINUTE` | `25` | Dakikada en çok bu kadar posta (iki şerit birlikte) |
| `SKYNOTIFY_DAILY_RECIPIENT_BUDGET` | `9000` | Günde en çok bu kadar alıcı (iki şerit birlikte) |

- Değer tam sayıdır. `0` o sınırı kapatır, ikisi de `0` ise bütçe yoktur
  (bütçeden önceki davranış). Başka bir değer açılışı durdurur.
- Sayaçlar Postgres'te (`mail_send_windows`): dakika ve saat pencereleri,
  şerit başına alınan satır sayısı. Bütün replikalar aynı satırları okur ve yazar,
  zaman olarak veritabanının saatini kullanır.
- Toplu şerit her sınırın en çok %70'ini alır (25'te 17, 9.000'de 6.300). Bir
  süreç toplu satırı yalnız `skynotify-backend send budget` advisory lock'u
  altında alır: pencereleri okur, kalan yer kadar satır alır, sayar, commit
  eder. Sonraki süreç bu sayıyı görür.
- Sistem şeridi (`/mail_tasks/single`) bütçe yüzünden hiçbir zaman beklemez ve
  düşmez: satırları her zaman alınır, işçiye verildikten sonra sayılır. Payını
  aşarsa toplu şerit o kadar geri çekilir.
- Dakika: önceki dakika, şimdiye bir dakika içinde kalan kısmı kadar sayılır
  (kayan pencere tahmini). Böylece bir liste payını bir dakikanın sonunda ve
  bir sonrakinin başında iki kez göndermez, dakikaya yayılır. Exchange
  dakikalık aşımı yalnız geciktirir.
- Gün: saat saat sayılır ve tahmin edilmez: son 24 saate giren her saatin
  toplamı (24 saat önceki anı içeren saat dahil, en çok bir saat fazla sayar,
  hiç eksik saymaz). Exchange'in alıcı sınırı kayan 24 saattir ve aşılınca
  hesap, giriş kodları dahil, hiçbir şey gönderemez.
- Bir süreç bütçe kilidini tutarken öteki süreçler onu beklemez
  (`pg_try_advisory_xact_lock`): toplu şerit o turu atlar, sistem şeridi
  hiç etkilenmez.
- Bütçe dolunca toplu satırlar `pending` kalır, dağıtıcının 10 saniyelik
  turunda yer açıldıkça gider. 190 kişilik bir duyuru dakikada 17 ile yaklaşık
  11 dakika sürer.
- Bir satır alındığında sayılır. Yeniden deneme yeniden sayılır. Kapanışta
  geri verilen satırın sayısı düşülmez. İki günden eski pencereler silinir.
  Ayrılmış alan adlı alıcı hiç alınmadığı için sayılmaz; kalıcı olarak
  reddedilen alıcı yalnız tek denemesiyle sayılır (Kanallar).

## Kısma ve görev düzeyinde işlemler (`SKYNOTIFY_THROTTLE_PAUSE`, `SKYNOTIFY_FAILURE_PAUSE_COUNT`, `SKYNOTIFY_FAILURE_PAUSE_PERCENT`)

Toplu şeridin iki koruması ve bir gönderimin üç düğmesi.

| Değişken | Varsayılan | Anlamı |
|---|---|---|
| `SKYNOTIFY_THROTTLE_PAUSE` | `5m` | Kısma yanıtından sonra toplu şeridin en az bekleyeceği süre. `0` kapatır, en çok `1h` |
| `SKYNOTIFY_FAILURE_PAUSE_COUNT` | `10` | Bir gönderimde röle bu kadar alıcıyı kalıcı olarak reddedince gönderim kendiliğinden duraklar. `0` hiç duraklatmaz |
| `SKYNOTIFY_FAILURE_PAUSE_PERCENT` | `10` | ... ve bu reddedilenler, rölenin kesin yanıt verdiklerinin (gönderilen + reddedilen) en az bu yüzdesiyse. 1–100 |

Yanlış değer açılışı durdurur. Açılış logu üç değeri de yazar.

**Kısma.** Röle hesabın yavaşlamasını isterse (SMTP `421`, `432` ya da
herhangi bir `4.7.x`; Graph `429` ya da `503`):

- Bütün süreçlerin toplu şeridi `SKYNOTIFY_THROTTLE_PAUSE` kadar, yanıtın
  `Retry-After`'ı daha uzunsa o kadar hiçbir satır almaz. Bekleme Postgres'te
  tek satırdır (`mail_bulk_holds`); daha uzun bir bekleme kısaltılmaz. Saat
  veritabanının saatidir.
- Yanıtı alan toplu satır `pending`'e döner, bekleme bitince yeniden denenir.
  **Deneme sayılmaz**: yanıt alıcıyla değil hesabın hızıyla ilgilidir. Hata
  sütununda yanıt kodu durur.
- Bir satır en çok 5 kısma yanıtını deneme saymadan geçirir
  (`mail_queue.throttles`). Sonrakinde olağan hata yoluna düşer: denemesi
  sayılır, şerit bekletilmez. Röle tek bir alıcıya kalıcı olarak `4.7.x`
  dönerse o satır sonunda başarısız olur, toplu şeridi her 5 dakikada bir
  sonsuza dek tutmaz.
- Sistem şeridi beklemeyi okumaz: giriş kodu gitmeye devam eder. Kısma yanıtı
  alan sistem satırı bugünkü gibi denemesini sayarak yeniden denenir, ama toplu
  şeridi o da bekletir.
- Log: `event=bulk_lane_throttled`, `held_until`. `GET /v1/mail_tasks/summary`
  `bulk_held_until` ile gösterir (bekleme yoksa `null`).

**Hata oranında kendiliğinden duraklama (listmonk deseni).** Bir toplu
gönderimin alıcısı rölede kalıcı olarak başarısız olunca (5 deneme bitti ya da
alıcının adresi reddedildi) gönderimin sayacı (`mail_tasks.send_failures`) artar.
Sayaç `SKYNOTIFY_FAILURE_PAUSE_COUNT`'a ulaşır ve reddedilenler gönderilenlerle
birlikte sayılanların en az `SKYNOTIFY_FAILURE_PAUSE_PERCENT`'i olursa gönderim
`paused_reason = failure_rate` ile duraklar. Log: `event=send_paused_failure_rate`.
Atlananlar (tercih, bastırma, rıza, ayrılmış alan adı, iptal) sayılmaz.

**Gönderim olayları.** `GET /v1/mail_tasks/{id}/events`
(`skynotify:mails:read`; her okuyan her gönderimin olaylarını görür) gönderimin
geçmişini eskiden yeniye verir:

| `kind` | Ne zaman | Ek alanlar |
|---|---|---|
| `approval_*` | gönderimin geldiği Mail onayı isteğinin olayları (`submitted`, `approved`, `rejected`, `withdrawn`, `sent`…) | `actor`, `note`, `approval_id` |
| `created` | gönderim oluşturuldu | `actor` (`person`, `service` ya da `system` = SkyNotify; adı `Notify`) |
| `scheduled`, `rescheduled` | gönderim zamanlandı; zamanı, değişkenleri ya da takibi değişti, ya da haber core'da onaylanan yeni sürüme geçti | `actor`, `scheduled_at` |
| `schedule_failed` | zamanlanmış gönderim gidemedi, artık gitmez | `reason` (gönderimin `schedule.error`'ı) |
| `fired` | zamanlanmış gönderimin alıcıları okundu ve kuyruğa girdi | |
| `queued` | ilk kuyruk satırı | `counts.recipients` |
| `paused` | duraklatıldı | `actor` (hata oranında yok), `reason` `operator`/`failure_rate` |
| `resumed` | sürdürüldü | `actor` |
| `retry_requested` | başarısızlar yeniden denendi (aşağıda) | `actor`, `reason` `with_uncertain` (belirsizler de istendiyse), `counts.requeued` |
| `retried` | saat başına bir satır: o saatte planlanan yeniden denemeler | `at` ilk, `until` son deneme, `counts.retries` |
| `cancelled` | iptal edildi | `actor`, `counts.cancelled` (atlanan bekleyenler) |
| `finished` | bekleyen ya da gönderilmekte olan alıcı kalmadığında; son alıcının yanıt anı (iptalde iptal anı) | `counts.sent`, `failed`, `skipped`, `cancelled`, `retries` |
| `bounced` | gönderildikten sonra gelen kesin ret raporu (adres yok, dolu kutu, politika, süre aşımı; gecikme değil) | `at` son rapor, `counts.bounced` |

- Aynı andaki olaylar tablodaki sırayla gelir. Hata gövdesi problem+json:
  bilinmeyen gönderim 404, bozuk kimlik 400.
- Zamanlama, duraklatma, sürdürme, iptal ve yeniden denemeler `mail_task_events`'e
  (göç `20261202150000`) yazılır; öbürleri gönderimin kendi satırlarından
  okunur. Göçten önceki duraklatma ve iptal yalnız gönderimin bugünkü
  sütunlarından (`paused_by`, `cancelled_by`) görünür; o zamanki sürdürme ve
  yeniden denemeler kaydedilmedi.
- Kişi adı: olay kaydındaki ad; kayıtta ad yoksa (gönderen) Keycloak'tan 2 sn
  içinde okunur, yetişmezse `null`. Silinmiş hesap ya da Keycloak'ta olmayan
  hesap `Silinmiş kullanıcı` (`deleted: true`). Hesap silme `mail_task_events`
  aktörünü ve gönderimin `paused_by`/`cancelled_by`'ını da değiştirir.
- `erase_after_send` gönderiminde satırlar yanıt yazılınca silindiği için
  `queued`/`finished` yoktur.

**Kişi geçmişi.** `GET /v1/recipients/history?email=` (`skynotify:mails:read`;
okuyan her adresin geçmişini görür) o adrese kuyruğa alınmış her postayı en
yeniden eskiye döner (sayfalı `_start`/`_end`, `X-Total-Count`,
`Cache-Control: no-store`). Adres bütün olarak ve büyük-küçük harf farkı
gözetmeden karşılaştırılır (`lower()`, indeks
`idx_mail_queue_recipient_address`, göç `20261202160100`).

- Her satır: kuyruk satırı (`status`, `error`, `skipped`, `undelivered`,
  `queued_at`, `sent_at`, `subject`), `content` (`available` ya da
  `deleted`: içerik süpürmesi gönderimin içeriğini ya da hesap silme postanın
  gövdesini boşaltmış), `tracking` (`tracked`, `first_open_at`,
  `first_likely_human_open_at`, `opens`, `clicks`, `last_clicked_at`; alıcının
  90 günlük penceresi içinde) ve `send` (`kind`, şablon, liste, gönderen,
  oluşturulma). İçerik `GET /v1/mail_tasks/{task_id}/queue/{id}/content` ile açılır.
- Her okuma yanıt verilmeden önce `recipient_history_views`'a yazılır: kim
  (sub, token adı), ne zaman, kaç satır ve adresin SHA-256'sı (adres
  saklanmaz). `SENT_CONTENT_VIEWS_RETENTION_DAYS` sonra içerik süpürmesi siler.
  Hesap silme kişinin adreslerinin okumalarını siler (`history_views_deleted`)
  ve okuyanı `Silinmiş kullanıcı` yapar. Hesapsız alıcı saklaması bir adresi
  kuyruk satırlarından boşaltırken o adresin okumalarını da aynı işlemde siler.
- Hesap silme ya da hesapsız alıcı saklaması adresi boşalttığı satır ve
  `erase_after_send` gönderimi bulunmaz.
- `email` geçerli bir adres olmalı (tek `@`, sekme/satır sonu/NUL yok, en çok
  320 bayt); değilse `400 validation.error`. Kodlanmamış `+` boşluk gelir, `+`
  diye okunur.

**Posta takibi (tek posta).** `GET /v1/mail_tasks/{id}/queue/{itemId}`
(`skynotify:mails:read`, kuyruk ve içerik gibi) bir alıcıya giden tek postayı
olaylarıyla döner (`Cache-Control: no-store`). Satır başka gönderimdeyse 404.

- Alanlar: `message_id` (`<satır id@SMTP_FQDN>`; Graph'la giden postada
  aynı değer `X-SkyNotify-Queue-Id` başlığındadır), alıcı (`recipient_full_name`,
  `recipient_email`, `recipient_sub`), teslim (`status`, `failure_class`,
  `error`, `last_failure`, `attempts`, `next_attempt_at`, `manual_retries`,
  `skipped`, `queued_at`, `sent_at`, `undelivered`, `undelivered_reason`, `suppressed_but_sent`),
  takip (`tracked`, `tracking_skip_reason`, `tracking_expired`), içerik
  (`content`, `content_expires_at`; içerik ucunun `access` değerleri) ve
  `attachments`.
- `events[]` eskiden yeniye: `queued`, `sent`, `bounced` (`bounce_kind`,
  `status`, `smtp_code`, `source`, `recipient_matched`), `suppressed` (adresi
  bu postanın hatası son kez bastırdıysa: `source`, `reason_code`), `skipped`
  (`reason`: hata sınıfı; iptalde gönderimin iptal anı, ötekinde kuyruğa alınma
  anı), `open` ve `click` (`source_class`, `automated_likely`; tıklamada
  `link`: `id`, `position`, `url`, `url_cleared_reason`, `label`,
  `label_source`, `role`), `content_viewed` (yalnız `skynotify:audit:read`:
  `actor`, `masked_by`). Aynı andaki olaylar bu sırayla dizilir.
- Elle yeniden deneme olay değildir (satır başına zamanı tutulmaz):
  `manual_retries` sayısı yeter. Deneme deneme geçmiş ve şikâyet (FBL) olayı
  tutulmaz.
- Gönderimin son postası gittikten 90 gün sonra, takip kapanınca ya da bu
  postanın kendisi gittikten 90 gün sonra (saklama işi kişinin olaylarını o
  zaman siler) açılma ve tıklama olayları verilmez, `tracking_expired: true`. Hesap silme alıcıyı
  `Silinmiş kullanıcı` yapar, adresi boşaltır; satır olduğu gibi döner.
- Her okuma yanıt verilmeden önce Kişi geçmişi gibi `recipient_history_views`'a
  yazılır (`results` 1, satırın adresinin SHA-256'sı).

`GET /v1/mail_queue/{itemId}` (`skynotify:mails:read`) bir kuyruk satırının
gönderimini döner: `{id, task_id}`. İleti kimliğinden (`<uuid@alan>`) satır
kimliğini ön yüz ayıklar; bulunmazsa 404, UUID değilse 400. Alıcı adı vermez,
okuma kaydı sayfanın kendi okumasıdır.

**Görev düzeyinde işlemler.**

| Uç | Ne yapar |
|---|---|
| `POST /v1/mail_tasks/{id}/pause` | Toplu şerit gönderimin satırlarını almaz. Gönderilmekte olan satırlar biter. Duraklamış gönderimde bir şey değişmez (200) |
| `POST /v1/mail_tasks/{id}/resume` | Satırlar yeniden alınır. O ana dek olan hatalar kabul edilmiş sayılır, hata sayacı sıfırlanır |
| `POST /v1/mail_tasks/{id}/cancel` | Bekleyen alıcılar `failed` + `error = 'cancelled'` yazılır, hiçbir şey denenmez. Gönderilmekte olan satırlar biter. Sonradan bir yeniden deneme ya da dolan kira bir satırı `pending`'e döndürürse temizleyici (reaper) onu da iptal yazar |

- Yanıt gönderimin kendisidir (`MailTaskItem`): `paused_at`, `paused_reason`
  (`operator` ya da `failure_rate`), `cancelled_at` ve
  `recipient_counts.cancelled`.
- Yalnız toplu gönderim (liste, grup, kişiler, Forms kaynağı, haber) için:
  tekil posta `409 mail_task.not_bulk`. İptal edilmiş gönderim duraklatılamaz ya
  da sürdürülemez (`409 mail_task.cancelled`). Bütün alıcıları bitmiş gönderim
  duraklatılamaz ya da iptal edilemez (`409 mail_task.finished`).
- Zamanını bekleyen gönderim (tekil dahil) iptal edilir, duraklatılıp
  sürdürülemez (`409 mail_task.not_started`)
  ([`docs/zamanlanmis-gonderim.md`](zamanlanmis-gonderim.md)).
- Kim: doğrudan gönderen (kişi; `skynotify:mails:write` ve `skynotify:mails:send` birlikte: ADMIN, YK; servis hesabı hiçbir zaman) her gönderimi; `skynotify:mails:write` yalnız
  kendi gönderdiğini (`sent_by`). Ötekine 403.
- Her duraklatma, sürdürme ve iptal kimin yaptığıyla (`actor_sub`, token'daki
  ad) `mail_task_events`'e yazılır; hata oranıyla duraklama SkyNotify adına
  (aktörsüz). Bir şey değiştirmeyen çağrı olay yazmaz.
- İptal edilen satır atlanmış sayılır: gönderimi `failed` okutmaz
  (`mail_task_status()`). Bir alıcısı gitmiş, kalanı iptal edilmiş gönderim
  `sent` okunur, `cancelled_at` ile gösterilir.
- Haber gönderiminde iptal edilen satır `source_ref`'ini bırakır: o alıcı
  "zaten aldı" sayılmaz. Aynı haber aynı kitleye yeniden gönderilince yalnız
  almamış olanlara gider (gitmiş ya da gönderilmekte olan satırlar dışlanır).
  Elle geri alınmış satır, önceki hatası belirsizse (`uncertain`) ya da birden
  çok geri alındıysa `source_ref`'ini korur: ilk postası gitmiş olabilir.
  İptal edilen gönderimin satırları hâlâ gönderiliyorsa ya da kuyruktaysa
  yeniden gönderim `409 news_send.cancel_finishing` (`params.task_id`) alır;
  iptal bitince açılır. Göç `20261031120000` eski iptal satırlarını temizler,
  `20261031120100`/`120200` kitle başına tekil indeksi iptal edilmemiş
  gönderimlerle sınırlar.
- Duraklatılan gönderimin bekleyen satırları "park edilir": `next_attempt_at`
  `2999-01-01` olur, şeridin alma sorgusu ve indeksi değişmeden onları hiç
  okumaz. Sürdürünce `now()`'a döner (bekleme süreleri sıfırlanır). Duraklama
  ya da iptalden sonra bir yeniden deneme ya da dolan kira bir satırı yeniden
  vadesine getirirse alma turu onu işçiye vermez: duraklatılmışsa yeniden park
  eder, iptal edilmişse `cancelled` yazar.
- Park yalnız gönderim hâlâ duraklatılmışken yapılır. Sürdürme, satırı
  duraklatılmış okuyan bir alma turuyla aynı anda olursa satır park edilmiş
  kalabilir (sürdürme o an satırı göremez). Temizleyici (reaper) her turda
  duraklatılmamış ve iptal edilmemiş gönderimin park edilmiş satırlarını
  `now()`'a döndürür.
- Geri dönüş: göçün down'ı park edilmiş satırları `now()`'a döndürür. Yalnız
  imaj geri alınacaksa önce duraklatılmış gönderimleri sürdürün: eski imajda
  sürdürme ucu yok.
- Eski imaj (yayın sırasında start-first) duraklatılmış gönderimin park
  edilmemiş satırlarını almaya devam edebilir; yeni imaj açılınca durur.

**Başarısızları yeniden dene.** `POST /v1/mail_tasks/{id}/retry-failed`
`{"include_uncertain": false}` (gövde isteğe bağlı). Ayrıntı:
[`docs/delivery-failures.md`](delivery-failures.md#retrying-a-sends-failures).

- Yalnız toplu gönderimin `transient` (geçici) hata sınıfındaki satırları
  `pending`'e döner: 5 otomatik deneme baştan (`attempts = 0`), hata
  `last_failure`'da kalır. `include_uncertain` belirsiz (`uncertain`)
  satırları da döndürür; posta iki kez gidebilir, yalnız
  `skynotify:mails:approve`, ötekine `403 mail_task.retry_uncertain_forbidden`.
- Kalıcı ret, bastırılmış, tercih/çıkış, ayrılmış alan adı, render ve iptal
  hiçbir parametreyle dönmez. Satır başına en çok 3 elle deneme
  (`manual_retries`); 4.'sü `left.exhausted`. Posta eki taşıyan satır dönmez
  (dosyası satır `failed` olunca silinir, eksiz giderdi): `left.attachment_gone`.
  Hesap silmenin boşalttığı satır `left.content_gone`. Arada bastırılan adres
  gitmez: geçici satır `left.suppressed` sayılır (başka satır döndüyse
  `suppressed` yazılır), belirsiz satır `uncertain` kalır. Hiçbir satır
  dönmeyen istek hiçbir şey yazmaz.
- Dönen satır alma turunda tercih, rıza ve çıkış denetiminden yeniden geçer.
  Duraklatılmış gönderimde satır park edilir, sürdürünce gider (`paused: true`).
- Yanıt `200 {requeued, left, round, paused}`. `409`: `mail_task.not_bulk`,
  `mail_task.cancelled`, `mail_task.content_cleared`,
  `mail_task.retry_window_passed` (7 günden eski), `mail_task.nothing_to_retry`
  (`params.left`).
- Kim: gönderen (`skynotify:mails:write`) kendi gönderimini;
  `skynotify:mails:approve` ve doğrudan gönderen (kişi; `skynotify:mails:write` ve `skynotify:mails:send` birlikte: ADMIN, YK; servis hesabı hiçbir zaman) her
  gönderimi.
- Gönderimin satırı kilitlenir: aynı anda iki istek tek tur sayar, ikincisi
  `nothing_to_retry` alır. Tur `retry_rounds + 1`, hata oranı sıfırlanır
  (`send_failures = 0`, sürdürme gibi), `mail_task_events`'e `retry_requested`.
- `GET /v1/mail_tasks/{id}`: `retryable` (şu an dönecek satır sayısı,
  belirsizler hariç), `retryable_uncertain` (`include_uncertain` ile aynı
  kurallarla eklenecek belirsiz satır sayısı; yalnız belirsizi kalan
  gönderimde onaycı düğmeyi bununla görür) ve `retry_rounds`. Reddedilecek
  gönderimde ikisi de 0. `/queue` satırında `last_failure` ve
  `manual_retries`. Göç `20261203120000` (yalnız ekleme).

## Motorun durumu ve ölçüleri

Motorun o anki durumu iki yerden okunur, ikisi de aynı işlevle
(`internal/mailer/engine.go`, `EngineState`) ve veritabanından: kaç replika
olursa olsun aynı sayılar görünür. Kişi, adres, gönderim ya da şablon adı
hiçbirinde yoktur.

**Panel:** `GET /v1/mail_tasks/summary` yanıtındaki `engine`
(`skynotify:mails:read`):

| Alan | Anlamı |
|---|---|
| `lanes.bulk`, `lanes.system` | Şeridin `pending` ve `processing` satırları; `oldest_pending_seconds`, vakti gelmiş en eski satırın kaç saniyedir beklediği (duraklatılmış gönderimin ve sonraki denemesini bekleyen satırın vakti gelmemiştir; vakti gelmiş satır yoksa `null`) |
| `budget.minute`, `budget.day` | `used` / `limit` iki şeridin, `bulk_used` / `bulk_limit` toplu şeridin payı. Bütçenin kendi hesabıdır; `limit` `0` ise sınır yoktur |
| `paused_sends` | Duraklatılmış gönderimler: `operator`, `failure_rate` |
| `uncertain_recipients`, `retryable_recipients` | Son 7 günün belirsiz ve "yeniden dene" ile geri konabilecek toplu alıcıları |
| `schedules` | Zamanlanmış gönderimler: `waiting` (henüz gitmemiş), `next_7_days` (bunların 7 gün içinde gidecekleri), `next_at` (en yakınının zamanı, gidemeyenin sonraki denemesi; yoksa `null`) |
| `last_24_hours` | Son 24 saatte `throttles` (toplu şeridi bekleten kısma yanıtı), `failure_pauses`, `retry_requests`, `uncertain`, `schedules_fired`, `schedule_failures` (zamanlanmış gönderimlerin gideni ve vazgeçileni; hesap silmenin durdurduğu da sayılır, geri yüklemenin kapattığı sayılmaz) |

Son 24 saatin sayıları `mail_engine_events`'ten gelir: tür ve zaman, başka bir
şey yok. 90 gün saklanır. Bir gönderimin kendi geçmişi `mail_task_events`'tedir.

**Ölçüler:** `GET /v1/metrics`, Prometheus metni. Yalnız kabın içinden
(`127.0.0.1`) okunur; ağdan ya da ingress'ten gelen istek 404 alır.

| Ölçü | Tür | Kaynak |
|---|---|---|
| `skynotify_sent_total{lane,channel}` | sayaç | süreç |
| `skynotify_send_failures_total{lane,class}` (`transient`, `permanent`, `uncertain`) | sayaç | süreç |
| `skynotify_throttle_events_total` | sayaç | süreç |
| `skynotify_schedule_fire_failures_total` (vazgeçilen zamanlanmış gönderim) | sayaç | süreç |
| `skynotify_panics_total{during}` (`send`, `bulk_take`, `consents`, `preferences`, `next_rows`; [her biri bir hatadır](delivery-failures.md#a-panic), yığını günlüktedir) | sayaç | süreç |
| `skynotify_inbox_items_written_total{source}` (`notification`, `approval`, `send`) | sayaç | süreç |
| `skynotify_queue_pending{lane}`, `skynotify_queue_processing{lane}`, `skynotify_queue_oldest_pending_seconds{lane}` | gösterge | veritabanı |
| `skynotify_budget_used{window}`, `skynotify_budget_limit{window}`, `skynotify_bulk_budget_used{window}`, `skynotify_bulk_budget_limit{window}` (`minute`, `day`) | gösterge | veritabanı |
| `skynotify_bulk_held`, `skynotify_bulk_held_until_seconds` (Unix zamanı, bekleme yoksa `0`) | gösterge | veritabanı |
| `skynotify_tasks_paused{reason}`, `skynotify_uncertain_rows`, `skynotify_retryable_rows` | gösterge | veritabanı |
| `skynotify_schedules{state}` (`scheduled`, `firing`), `skynotify_schedules_due` (zamanı gelmiş ama gitmemiş; yeniden denenen de sayılır) | gösterge | veritabanı |
| `skynotify_engine_state_read` | gösterge | son veritabanı okuması başarılıysa `1` |

`lane` kuyruğun şerididir: `bulk` ya da `system`. Süreç sayaçları süreç
başlayınca sıfırlanır; birden çok replikada sayaçlar toplanır, göstergeler
toplanmaz. Göstergeler en çok 15 saniye eskidir. Veritabanı 2 saniyede yanıt
vermezse göstergeler yazılmaz, `skynotify_engine_state_read` `0` olur, sayaçlar
yine gelir.

`skynotify_send_failures_total` yalnız kesin vazgeçilen satırları sayar: yeniden
denenecek geçici hata sayılmaz, denemeler bitince `transient` olarak bir kez
sayılır. Kirası dolan toplu satır `uncertain` sayılır; onu gönderen süreç
sonucu sonradan yazarsa satır ikinci kez sayılabilir (gittiyse
`skynotify_sent_total`'da, kesin hataysa kendi sınıfında). Kesin sayı için
gönderimin satırlarına bakın, sayaçlar eğilimi gösterir.
