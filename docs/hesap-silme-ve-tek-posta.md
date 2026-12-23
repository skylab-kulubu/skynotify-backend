# Hesap silme ve servisin tek postası

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Hesap silme (Account erasure)

`PUT /v1/account-erasures/{request_id}` core'un silme komutudur ([ADR 0051](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0051-core-orchestrates-cross-service-erasure.md)).
**Uygulama izni** (Microsoft Graph kalıbı): yalnız `core-erasure`'ın servis
hesabı token'ı çağırabilir; kişi token'ı rolü taşısa da `403
erasure_forbidden` alır. `/v1`'in `skynotify:access` zincirinden önce kayıtlıdır
ve `/v1`'in token denetiminden geçmez: token realm'in JWKS'i ile kendi kurallarıyla doğrulanır ve
`azp` = `core-erasure`, `client_id` = `azp` (servis hesabı; kişi token'ında
`client_id` yoktur), `aud` ∋ `skynotify`, `resource_access.skynotify.roles` ∋
`skynotify:account:erase` ister. Çağıran istemci başına dakikada 60 istek;
fazlası `429 erasure_rate_limited` + `Retry-After`. Uç public'tir
(`api.yildizskylab.com/api/skynotify/v1/account-erasures/…`, API belgesinde
"Service" etiketiyle); core yine iç Docker adresinden çağırır. 2026-12'ye kadar
yolu `/internal/v1/account-erasures` idi ve yalnız iç ağa açıktı; eski yol
kaldırıldı (`404`). core'un kişiyi sildiğini Notify
core'dan öğrenir, komuttan değil: kapı Redis'i okurken core'un işaretinden,
yoksa kapının kendi kaydından (`core.account.erasure_started`) ya da core'a
sorarak; sonra kişiyi ilk silmeden önce kendi kaydında engeller
([`docs/account-access-gate.md`](account-access-gate.md#account-erasure)). Ayrıntı:
[`docs/data-lifecycle.md`](data-lifecycle.md#account-erasure).

### Kayıt bırakmayan posta (`erase_after_send`)

core, silinen kişiye iki posta atar: "talebin alındı" ve "hesabın silindi".
İkisi de kişinin silme komutu SkyNotify'da koştuktan sonra gelir, yani artık
onları silecek bir komut yoktur. Bu yüzden `POST /v1/mail_tasks/single`
gövdesinde `erase_after_send: true` taşırlar:

- Yalnız servis token'ı ister; kişinin token'ı `400
  mail_task.erase_after_send_not_allowed` alır ve hiçbir şey kuyruğa girmez.
- Takip edilmez: `SKYNOTIFY_TRACKING_SYSTEM` açık olsa da piksel, tıklama
  adresi ya da Keycloak hesap sorgusu yoktur. Sistem şeridinden gider.
- Satır sonucu yazıldığı anda (gönderildi, kalıcı hata, kuyruğa girerken
  atlandı, iptal) kendiliğinden silinir: alıcı `Silinmiş kullanıcı`, adres,
  konu, gövde ve gönderimin değişkenleri boş. Satır, durumu ve tarihleri kalır,
  sayılar bozulmaz. Bu, hesap silmenin "mail to the person" adımının
  bıraktığıyla aynıdır. Kodlardan oluşan hata kalır; adresi anabilecek
  başka hata gider. Kalıcı ret adresi bastırma listesine yazmaz.
- Sonuç yazılana kadar (bekleyen, yeniden denenecek satır) posta olduğu gibi
  durur, çünkü yeniden deneme onu gönderir.
- İş tetikleyicidedir (migration `20261031230000`), mailer'ın kendi
  sorgularında değil: sonucu yazan her yol ondan geçer.
- Yanıt `erase_after_send: true` ve takip edilmeme nedenini,
  `tracking_skip_reason: "erase_after_send"`, der; nedeni gönderim listesi, gönderimin
  kendisi ve takip raporu da taşır.

### Tek postada tekrar anahtarı (`Idempotency-Key`)

Servis `POST /v1/mail_tasks/single`'a isteğe bağlı `Idempotency-Key`
başlığı gönderebilir.
Kural `POST /v1/notifications`'ınkiyle aynıdır, yalnız başlık burada zorunlu
değildir:

- Anahtar 1–255 görünür ASCII karakterdir; aynı postanın her denemesinde
  aynıdır (core'un kalıbı `core:<tür>:<kayıt>:v1`). Kapsam servis başınadır
  (`sent_by`): iki servisin aynı anahtarı ayrı postalardır.
- **Anahtara adres, ad ya da kişi kimliği (`sub`) konmaz.** Kaydın kendi
  kimliği kullanılır (bilet, yanıt, silme isteği). Anahtar 72 saat olduğu gibi
  saklanır; içinde kişi olursa, alıcısının kaydını tutmayan posta
  (`erase_after_send`) da onu tutmuş olur.
- Aynı anahtar ve aynı istek: posta yeniden kuyruğa girmez; ilk yanıt
  (`201`, aynı gövde) `Idempotent-Replayed: true` ile döner.
- Aynı anahtar, başka istek (gövdenin SHA-256'sı farklı): `422
  mail_task.idempotency_key_reused`, hiçbir şey kuyruğa girmez.
- Aynı anda gelen aynı anahtarlı istekler tek gönderim yazar: anahtar
  gönderimle aynı işlemde yazılır, ikinci istek ilkinin yanıtını alır.
- Kişinin token'ı başlık gönderemez (`400
  mail_task.idempotency_key_not_allowed`); geçersiz anahtar `400
  mail_task.idempotency_key_invalid`.
- Yalnız kuyruğa giren posta anahtarını saklar: reddedilen istek (`4xx`,
  `503`) anahtar bırakmaz, aynı anahtarla yeniden denenebilir. Bu yüzden
  `422 mail_task.idempotency_key_reused` yalnız o anahtarla bir posta
  kuyruğa girmişse döner; çağıran bunu "önceki denemem gitti" diye
  okuyabilir (core'un hoş geldin postası böyle okur: şablon anahtarı 404
  alırsa aynı anahtarla şablon id'siyle dener). Sözleşme testi
  `single_idempotency_routes_test.go`.
- Anahtar 72 saat tutulur (`mail_task_idempotency_keys`; içerik süpürmesi
  siler). Sonra aynı anahtar yeni bir postadır. Başlıksız istek bugünkü gibi
  çalışır; Keycloak SPI'ı ve Forms etkilenmez.

### Posta eki (`attachments`, Mail attachment)

Servis tek kişiye giden postasına dosya ekleyebilir ([ADR 0082](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0082-the-ticket-qr-is-signed-and-static-the-ticket-page-is-a-link-and-core-renders-the-pdf.md)). İlk kullanıcı core'un PDF biletidir.

```json
"attachments": [{"filename": "bilet-gecekodu-2026.pdf", "content_type": "application/pdf", "content_base64": "JVBERi0x…"}]
```

- **Nerede:** `POST /v1/mail_tasks/single` ve tek alıcılı
  `POST /v1/notifications`. Yalnız servisin token'ı gönderir; kişinin token'ı
  `400 attachment.service_only` alır. Bildirimde alıcı sayısı 1 değilse
  `400 attachment.single_recipient_only`. Ek yalnız e-postaya gider; kutu
  onu yok sayar.
- **Toplu uç ek almaz:** `POST /v1/mail_tasks` (liste, grup), Mail onayı
  (`/v1/mail_approvals`, yeniden sunma dahil) ve haber gönderimi
  `400 attachment.not_allowed` döner; Forms kaynağı gövdesi bilinmeyen alanı
  zaten `400 validation.error` ile reddeder. Toplu postaya kişiye özel dosya
  konmaz.
- **Sınırlar:** en çok 2 dosya (`attachment.too_many`); tür
  `application/pdf` ya da `image/png` (`attachment.type_not_allowed`;
  parametre ve büyük harf yok sayılır); dosya türünün imzasıyla başlamalı
  (`%PDF-`, PNG imzası; değilse `attachment.content_type_mismatch`); içerik
  standart base64, dolgulu (`attachment.content_invalid`); çözülmüş toplam
  en çok 2 MB (`attachment.too_large`). Hepsi `400`, `params.index` hangi
  dosya olduğunu söyler. Sağlayıcıların sınırı çok daha yüksek (Gmail ve
  Exchange Online ~20–25 MB, Graph JSON isteği 4 MB, SES v2 40 MB, Postmark
  10 MB; Postmark da yasak liste yerine izinli tür listesi kullanır):
  sınır, eki olağan bir işlem postası gibi tutmak için düşük. 2 MB, Graph'ın
  4 MB isteğine iki yolda da sığan en büyük değer: JSON yolunda dosya bir kez
  base64 (~2,7 MB), MIME yolunda iki kez (~3,7 MB, satır sonlarıyla); geriye
  postanın HTML'ine yer kalır. Arka planlı sertifika PDF'leri 512 KB'ı aşıp
  eksiz gidiyordu.
- **Dosya adı** reddedilmez, sadeleşir: Türkçe harf Latin karşılığına, boşluk
  `-`'ye döner; harf, rakam, `.`, `-`, `_` dışındaki karakter ve yol düşer;
  türün uzantısıyla (`.pdf`, `.png`) biter; en çok 100 karakter. Boş kalırsa
  `ek.pdf`. **Dosya adına kişinin adı konmaz:** ad, gönderimin raporunda kalır.
- **Gönderim:** SMTP yolu (kapalı yol ve XOAUTH2 şeridi) postayı
  `multipart/mixed` yazar: önce gövde (düz metin ve HTML alternatifi), sonra
  her dosya base64, `Content-Disposition: attachment; filename="…"`. Graph
  JSON yolu dosyayı `message.attachments[]` içinde
  `#microsoft.graph.fileAttachment` (`name`, `contentType`, `contentBytes`)
  olarak gönderir; `saveToSentItems: false` korunur, istek 4 MB'ı aşarsa
  bugünkü gibi gönderilmez. Graph MIME yolu (List-Unsubscribe'lı posta,
  ör. tek alıcılı isteğe bağlı bir bildirim) SMTP'nin yazdığı aynı
  `multipart/mixed` postayı gönderir, ek onda da vardır.
- **Saklama:** dosya `mail_attachments` tablosunda kuyruk satırının
  yanında **yalnız gönderilene kadar** durur. Satırın sonucu yazıldığı anda
  (gönderildi, kalıcı hata, kuyruğa girerken düşen satır, iptal, geri yükleme
  sonrası kapatma) bir tetikleyici aynı işlemde dosyayı siler (migration
  `20261122150000`); başlatma sırasında hâlâ çalışan eski imajın yazdığı
  sonuç da buna dahildir. Geriye yalnız dosyanın adı, türü ve boyutu kalır;
  gönderilmiş postanın dosyası hiç saklanmaz. Bu kayıt içerik süpürmesi
  gönderimin içeriğini boşaltınca silinir; satır silinince onunla gider.
  Hesap silme kişiye giden postanın eklerini (bekleyenin dosyasını,
  gönderilmişin kaydını) siler (`attachments_deleted`).
- **Yanıt:** gönderimin yanıtı `attachments` sayısını söyler
  (`/single`'da üst düzeyde, bildirimde `channels.email.attachments`); ek
  yoksa ya da satır kuyruğa girerken düştüyse (ayrılmış alan, bastırılmış
  adres) alan yazılmaz. `GET /v1/mail_tasks/{id}/queue` her satırın ekini
  (`attachments`, eksiz satırda `[]`) ad, tür ve boyutla gösterir, dosyayı
  göstermez.
- **Tekrar anahtarı:** ek isteğin özetine (`request_sha256`) girmez. Core
  denemede PDF'i yeniden üretir; yeni PDF'in baytları (oluşturma zamanı)
  farklıdır ama posta aynıdır. Aynı anahtarla tekrar ilk yanıtı alır ve yeni
  dosya yazılmaz; giden dosya ilk isteğinkidir. Eksiz istekte özet, ek
  desteğinden önceki özetle aynıdır (alan `omitempty`): açık anahtarlar yayın
  sırasında geçerli kalır.
- **Sayım:** `mail_attachments_queued` (gönderim, dosya sayısı, toplam bayt)
  ve `mail_attachments_sent` (satır, dosya sayısı, toplam bayt) log satırları;
  ad, dosya ya da kişi yazılmaz. Gönderilmeden önce dosyası boşalmış satır
  (ör. elle yeniden denenen satır) eksiz gider ve `mail_attachment_missing`
  yazılır.
- **Geri alma:** eski imaja dönüşte tablo yerinde kalır, eski imaj okumaz;
  kuyrukta bekleyen ekli posta eksiz gider, tetikleyici dosyayı yine siler.
  Core tarafında kapatma `TICKET_PDF_ATTACHMENT=off`.
