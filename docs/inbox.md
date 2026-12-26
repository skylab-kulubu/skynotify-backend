# Uygulama içi kutu ("Bildirimlerim"): `inbox` kanalı ve `/v1/me/inbox`

Kulübün iletişimi tek servisten, SkyNotify'dan geçer; uygulama içi kutu onun
bir kanalıdır ([ADR 0070](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0070-communication-is-one-service-core-says-what-and-to-whom-the-service-picks-the-channel.md)). Hesap
Merkezi'nin "Bildirimlerim"i ve sky-app (Mobile Lab) bu
sözleşmeyi okur.

## Kısaca

Türün kanallarında `inbox` varsa her alıcıya, tercihine bakılmadan, bir kutu
öğesi yazılır (türün kutu metni, bildirim başına bir kez render edilir; kuyruğa
girmez). Kişi kendi öğelerini kendi token'ıyla okur ve işaretler:
`GET /v1/me/inbox` (imleçli, yeniden eskiye), `GET /v1/me/inbox/counts`,
`POST /v1/me/inbox/{id}/seen|read|unread|archive`, `POST /v1/me/inbox/read-all`,
`POST /v1/me/inbox/seen-all`. Token `aud`'unda `skynotify` olmalı
(`V1_TOKEN_AUDIENCE_MODE`'dan bağımsız) ve kişi token'ı olmalı; rol, ve
`skynotify:access`, istenmez. Başkasının öğesi `404`. Aynı zincirdeki öteki
kişi ucu: `GET /v1/me/email-delivery` (bkz. [bastırma listesi](geri-donen-posta.md#geri-dönen-posta-ve-bastırma-listesi-mail_bounces-mail_suppressions)). Öğe en çok 90 gün kalır
(bildirimin `expires_at`'i daha erken silebilir); kutu süpürmesi saatte bir
siler, hesap silme kişinin bütün öğelerini siler. Bu sürümden önceki imaja
dönmeden önce `inbox`'ı türlerden çıkarın.

## Kutuya ne düşer

- Bir Bildirim türünün `default_channels`'ında `inbox` varsa
  `POST /v1/notifications` her alıcı için bir kutu öğesi yazar.
- **Kutu tercihten bağımsızdır**: isteğe bağlı türde de kişinin
  `allowed_channels`'ına bakılmaz, `[]` olan kişi de öğesini alır. E-posta
  tercihe bakmaya devam eder. Türün kanallarında `inbox` yoksa (ör.
  Keycloak'ın hesap postaları, `/single`) kutuya hiçbir şey düşmez.
- Kutu adres istemez: kişinin `sub`'ı kutusudur, Keycloak'a sorulmaz.
- Öğe asıl kaydın (bilet, sertifika, duyuru) kopyası değildir: türün kutu
  metninden render edilen kısa bir başlık, özet ve bağlantı.
- Öğe bildirimin kendi işleminde yazılır, kuyruğa (`mail_queue`) girmez: veri
  veritabanından çıkmadığı için deneme, şerit ve gönderim bütçesinin
  yapacağı bir şey yoktur. Aynı `Idempotency-Key` ile tekrar ikinci öğe
  yazmaz; bir bildirim bir kişiye en çok bir öğe yazar. Bu, "teslim satırı
  işlenince yazar" önerisinden bilinçli bir sapmadır: idempotency ile atomik, e-posta bütçesini
  yemez, `mail_queue` CHECK'ine `inbox` girmediği için eski imaja dönüşte kutu
  satırı e-posta olarak gidemez.

## Türün kutu metni

`PUT /v1/notification_types/{key}` gövdesinde `inbox` (Template seed yazar):

```json
{
  "category": "events",
  "required": false,
  "default_channels": ["email", "inbox"],
  "lane": "bulk",
  "inbox": {
    "title": "{{.EventName}} yarın",
    "summary": "Saat {{.Time}}",
    "link": "/events/{{.EventID}}"
  }
}
```

- `inbox` kanallarda `inbox` varken zorunlu
  (`400 notification_type.inbox_variant_required`), yokken reddedilir
  (`400 notification_type.inbox_variant_unused`). `inbox`'sız `PUT` kayıtlı
  metni siler.
- Üç alan Go `text/template`'tir; yalnız bildirimin `variables`'ını okur
  (kişinin adı ve adresi yoktur, `.FullName`/`.Email` kullanılmaz). Bildirimde
  olmayan bir değişken render hatasıdır (`missingkey=error`), boş yazılmaz.
- `link` boş (bağlantı yok), tek `/` ile başlayan uygulama içi yol
  (`/events/…`, `/news/…`) ya da `yildizskylab.com` veya bir alt alan adında
  `https://` adresidir (`https://my.yildizskylab.com/…`, Hesap Merkezi web).
  Host metinde açıkça yazılır; değişken yalnız yolu, sorguyu ya da parçayı
  doldurabilir. Başka alan adı, `http://`, kullanıcı bilgisi, port, `//`, ters
  bölü ve değişkenle başlayan bağlantı reddedilir
  (`400 notification_type.inbox_variant_invalid`, `params.part`): öğe açık
  yönlendirme olamaz. Render edilen bağlantı aynı kuralla yeniden denetlenir
  (boşluk ve kontrol karakteri de yok); tutmazsa öğe yazılmaz.
- Metin sonsuz ya da büyüyen bir şey çalıştıramaz: aşağıdaki `not_allowed`
  kuralı seed için de geçerlidir
  (`400 notification_type.inbox_variant_invalid`, `params.part`, `params.name`).
- Metin düz metindir; istemciler HTML olarak yorumlamaz.
- Okuma: `GET /v1/notification_types[/{key}]` her türde `inbox` döner (`null`:
  metni yok). Türün kutuya gidip gitmediğini `default_channels` söyler.

### Operatörün metni

`PATCH /v1/notification_types/{key}`
([`notifications.md`](notifications.md#operatörün-değişikliği)) metni
yukarıdaki kurallarla denetler, ama `422` ile: metin
`sample_variables`'la render edilir.

- `sample_variables`'ta olmayan üst düzey değişken
  `422 notification_type.unknown_variable` (`params.name`, `params.field`).
- Söz dizimi, sınır ya da bağlantı hatası
  `422 notification_type.inbox_variant_invalid` (`params.errors`: `field` ve
  `code`: `syntax`, `not_allowed`, `render`, `empty`, `too_long`,
  `link_not_allowed`).
- `not_allowed` (`name`: ne olduğu): `define`, `block`, `template`; metin
  üreten fonksiyonlar (`print`, `printf`, `html`…); bir değişkenin adı dışında
  bir şey üzerinde `range` (sayı, `$n`, `.`) ve iç içe `range`. `range .Items`
  ve `range $i, $x := .Items` serbesttir. Push alan türde telefonda
  görünmemesi gereken alan da `not_allowed`'dır
  ([`push.md`](push.md#kutu-metni-telefonda)).
- Render 64 KB'ta kesilir (`too_long`).
- Türün `sample_variables`'ı yoksa yalnız söz dizimi ve bağlantı denetlenir;
  yanıtta `warnings: ["no_sample"]` vardır.
- Kutu kanalı kapalıyken verilen metin de denetlenir ve saklanır,
  kullanılmaz.

### Önizleme

`POST /v1/notification_types/{key}/inbox/preview` (`skynotify:templates:read`),
gövde `{"inbox"?, "variables"?}`. `inbox` yoksa türün metni, `variables` yoksa
`sample_variables` kullanılır; `variables` en çok 64 KB JSON'dur. Yanıt render edilmiş `{title, summary, link}`;
render edilmiyorsa `422 notification_type.inbox_variant_invalid` ve
`params.errors`'ta her alanın hatası (`unknown_variable` ve `not_allowed`'da
`name` da). Hiçbir
şey yazılmaz, gönderilmez.

## Gönderim (`POST /v1/notifications`)

- Kutu metni bildirim başına bir kez render edilir. Render edilmezse ya da
  sınırı aşarsa (başlık boş ya da 200 karakterden uzun, özet 1000'den uzun,
  bağlantı geçersiz) hiçbir öğe yazılmaz, bütün alıcılar `inbox.failed`'da
  sayılır, e-posta yine gider. Log satırı yalnız tür ve parçayı yazar.
- `expires_at` (isteğe bağlı, RFC 3339, gelecekte): bildirimin konusu daha
  erken biterse (etkinlik bitti) öğeler o an gider. 90 günden ileri bir tarih
  90 güne kısalır. Geçmiş tarih `400 notification.expires_at_past`.
- Yanıtta `channels.inbox`: `queued` yazılan öğeler, `failed` render
  edilemeyenler, `task_id` her zaman `null`.

## Mail onayı (`SKYNOTIFY_APPROVAL_INBOX`)

`off` (varsayılan) ya da `on`. Açıkken Mail onayının iki bildirimi postanın
yanında kutuya da yazılır. SkyNotify öğeyi kendisi yazar
(`notifications.sent_by = skynotify`, kaynak `mail_approval`); metin, postayla
aynı anahtarlı Bildirim türünün kutu metnidir.

| Tür | Kime | Ne zaman gider | Metnin değişkenleri |
|---|---|---|---|
| `mail.approval-requested` | `skynotify:mails:approve` taşıyan herkes, isteği sunan hariç | istek karara bağlanınca (kim karar verirse versin) ya da sunan geri çekince, en geç süresi dolunca | `RequestId`, `TemplateName` |
| `mail.approval-resolved` | isteği sunan; kararı kendisi verdiyse yazılmaz | 90 günde | `RequestId`, `TemplateName`, `Decision` (`approved`, `rejected`, `returned`, `expired`, `cancelled`) |

- **Rolünü sonradan kaybeden** onaycı öğeyi karara ya da süre dolana kadar
  görmeye devam eder.
- **Ayar kapatılınca** yeni öğe yazılmaz; açıkken yazılmış bekleme öğeleri
  karar verilince yine kalkar.
- **Adres gerekmez.** Adresi olmayan ya da doğrulanmamış onaycı ve gönderen
  postayı alamaz, öğeyi alır.
- **Metinde kişi, adres ve not yoktur.** `Decision` bir koddur, metin onu
  `{{if eq .Decision "approved"}}` ile cümleye çevirir.
- **Bağlantı her zaman vardır.** Türün metni vermezse istek sayfası
  (`<SKYNOTIFY_UI_URL>/mail-approvals/show/<id>`) yazılır.
- **Tür hazır değilse** (yazılmamış, arşivli, kanallarında `inbox` yok ya da
  metin render edilmiyor) öğe yazılmaz, posta aynen gider; log
  `"event":"mail_approval_inbox_skipped"`.
- **Bir kez.** İsteğin her sunuluşunda bir kişiye bir bekleme, bir sonuç öğesi.
  Öğe yazılmadan karara bağlanan istek için bekleme öğesi yazılmaz.
- Posta gibi en iyi çaba: öğe yazılamazsa onay işlemi etkilenmez, API yanıtı
  (`notification`) yalnız postayı anlatır.

## Elle gönderim (`MANUAL_INBOX_CHANNEL`)

`off` (varsayılan) ya da `on`; başka değer açılışı durdurur. Açıkken elle
yapılan bir gönderim postanın yanında, ya da onun yerine, kutuya da yazar.
Kapalıyken `inbox` isteyen istek `400 send.inbox_not_enabled` alır, ötekiler
eskisi gibidir (`channels: ["sms"]` bile yok sayılır).

`POST /v1/mail_tasks` (Keycloak grubuna), `POST /v1/mail_tasks/scheduled/list`
(gruba), `POST /v1/mail_tasks/form-source` (formu yanıtlayanlara) ve
`POST /v1/news_sends`:

```json
{
  "channels": ["email", "inbox"],
  "inbox": {"title": "Buluşma cuma günü", "summary": "Saat 18.00", "link": "/events/1"}
}
```

- `channels`: `email` (yazılmazsa bu), `inbox` ya da ikisi. Yalnız `inbox`
  ise hiç posta kuyruğa girmez, gönderim "gönderildi" okunur. `template_id`
  yine zorunludur, ama değişkenlerine bakılmaz.
- `inbox.title` zorunlu, en çok 200 karakter; `summary` en çok 1000. Haberde
  yazılmayan alan kayıttan gelir: başlık, özet, "Devamını oku" adresi.
- Metin herkese aynı, yazıldığı gibi gider: değişken, e-posta adresi, cep
  telefonu ve kulübün dışında bir web adresi taşıyamaz. `link` türün kutu
  metnindeki kurala uyar (uygulama içi yol ya da `yildizskylab.com`).
  `400 send.inbox_invalid`, `params.part` (`title`, `summary`, `link`) ve
  `params.reason` (`empty`, `too_long`, `variable`, `contact`, `web_address`,
  `link_not_allowed`, `render`). Kişi adı denetlenemez; yazan sorumludur.
- Öğe 90 gün kalır.

**Kime.** Postanın kitlesine, hesabıyla:

| Alıcı | Posta | Öğe |
|---|---|---|
| hesabı ve adresi olan | gider | yazılır |
| adresi bastırılmış, ayrılmış ya da hiç yok | gitmez | yazılır |
| grubun kapalı ya da adresi doğrulanmamış üyesi | gitmez | yazılmaz (`group_skipped`) |
| kategoriyi kapatmış ya da duyuru akışından çıkmış | gitmez | yazılmaz (`preference`) |
| hesabı kapalı ya da siliniyor | gitmez | yazılmaz (`disabled`) |
| kaydın öğesini başka bir gönderimden almış (haber) | "bir kez" kuralı | yazılmaz (`already_received`) |

Bir haber bir kitleye bir kez gönderilir, kanalı ne olursa olsun: yalnız kutuya
giden haber aynı kitleye sonradan postalanamaz (`409 news_send.already_sent`).
İki kanal da isteniyorsa ilk gönderimde ikisi birlikte seçilir.

Haberde kitleyi core verir ve adressiz üyeyi saymaz: ona öğe de gitmez.
Tercihler, postada olduğu gibi, `SKYNOTIFY_BULK_PREFERENCE` açıkken sorulur.

**Forms kaynağı.** Yanıtlayanlar adresleriyle bilinir; hesaplarını gönderimden
hemen önce core söyler. Yalnız hesabın doğrulanmış adresi eşleşir (ana adres,
bağlı okul adresi, doğrulanmış kişisel adres).

| Yanıtlayan | Öğe |
|---|---|
| hesabı olan | yazılır; iki adresiyle yanıtladıysa bir tane |
| hesabı olmayan ya da adresi iki hesapta görünen | yazılmaz (`no_account`) |
| hesabı kapalı | yazılmaz (`disabled`) |
| `duyuru`'da: adreslerinden birinden duyurudan çıkmış ya da kategoriyi kapatmış | posta gitmez, öğe de yazılmaz (`preference`) |
| `duyuru`'da: Member ya da yıl üyesi değil, duyuru izni de yok | posta gitmez, öğe de yazılmaz (`no_consent`) |

`islem` gönderiminde izin aranmaz: posta her yanıtlayana gider, öğe de hesabı
olan her yanıtlayana. İzin gönderim anında bir kez okunur: sonradan izin veren
postayı alabilir, öğe almaz; sonradan geri çekenin öğesi durur. core yanıt
vermezse gönderim yapılmaz (`503 send.inbox_accounts_unavailable`), kaynak
tüketilmez. Çıktığı adresinden başka adresle yanıtlamamış kişi duyuruyu sonradan
açtıysa, `SKYNOTIFY_BULK_PREFERENCE` kapalıyken ona posta gitmez, öğe de
yazılmaz. Kanalı her kopya bu sürüme geçince açın: eski kopya onaylanan isteği
yalnız postayla gönderir.

**Kutusu olmayanlar.** Dahili liste ve tek alıcı yalnız adres
taşır: `400 send.inbox_needs_accounts` (Mail onayına sunulurken de). core'da
onaylanan haber (`POST /v1/news_sends/approved`)
`400 send.inbox_not_supported`. Ticari içerikli gönderim
`400 send.inbox_promotional`: onayı her posta çıkarken denetlenir, öğe ise
hemen yazılır.

**Mail onayından geçen gönderim.** `POST /v1/mail_approvals` bir Keycloak
grubuna, bir Forms kaynağına ya da ekiplere (`team_ids`, serbest duyuru dahil)
sunulurken aynı
`channels` ve `inbox`'ı alır.

- Onaylayan `GET /v1/mail_approvals/{id}` yanıtında `channels`'ı, `inbox`
  metnini ve `channel_counts`'u görür: **en çok** kaç kişiye posta, en çok kaç
  kişiye öğe. Tercihler ve bastırılmış adresler gönderim anında okunur, bu
  sayıdan düşülmemiştir; gerçek sayılar onaydan sonra `result`'tadır. İki bildirim
  postası `Channels` değişkenini taşır ("E-posta", "Uygulama içi kutu",
  "E-posta ve uygulama içi kutu").
- `approve` ve `return` gövdesi `channels` (bütünü: kutuyu ekler ya da
  çıkarır) ve `inbox` (metnin bütünü) alır. Değişiklik geçmişe
  `changes[].field` `channels` ve `inbox` olarak yazılır ve sunana söylenir.
  `return` için `body_variables`, `channels`, `inbox`'tan biri yeter.
- Sunulan `tracking` yalnız kutuya giden istekte de saklanır: takip yalnız
  postada vardır, onaylayan postayı eklerse posta takipli gider.
- Onay sürerken istek reddedilip başka amaç, kategori ya da kanalla yeniden
  sunulursa onay `409 mail_approval.changed` alır, bir şey gönderilmez:
  tercihler eski kategori için sorulmuştur. Onaylayan okuduğu `revision`'ı
  gönderdiyse arada değişen her istek bu yanıtı alır
  ([zamanlanmis-gonderim.md](zamanlanmis-gonderim.md#onaylanan-sürüm-ve-geri-çekme)).
- Öğeler onayda, postanın kuyruk satırlarıyla aynı işlemde yazılır: ret, geri
  gönderme ve süre dolması öğe yazmaz, onayı yinelemek ikinci öğe yazmaz.
  Ekip postasında iki ekipteki kişi tek öğe alır.
- Onaylanmış isteğin `result.inbox`'ı yazılan ve atlanan sayılarıdır.
- Kanal sunulduktan sonra kapatılmışsa onay `409 send.inbox_not_enabled`
  alır: istek sessizce yalnız postayla gitmez. Onaylayan `channels:
  ["email"]` ile onaylar ya da reddeder.
- Metin hesap silmede boşaldıysa onay `400 send.inbox_invalid` (`title`,
  `empty`) alır; onaylayan metni yeniden yazar.

**Taslak.** [Gönderim taslağı](gonderim-taslagi.md) `channels` ve `inbox`'ı
saklar; gönderilirken buradaki kurallar geçerlidir.

**Ne zaman ve kaç kez.** Öğeler kuyruk satırlarıyla aynı işlemde yazılır,
zamanlanmış gönderimde zamanı gelince. Bir gönderim bir kişiye en çok bir öğe
yazar (tekil indeks).

- "Başarısızları yeniden dene" yalnız postayı kuyruğa alır.
- "Eksik kalanlara gönder" ilk gönderimin kanallarına ve metnine uyar, öğesi
  olana ikincisini yazmaz.
- Test postası ve haber denemesi öğe yazmaz.
- İptal, gidecek postayı durdurur; yazılmış öğeler kalır (yanıtta
  `inbox_written`).
- Yalnız kutuya giden gönderim kimseye öğe yazamayacaksa yapılmaz:
  `422 send.inbox_no_recipients` (haberde `news_send.no_recipients`),
  zamanlanmışta `audience_empty`.

**Sayılar.** `POST /v1/mail_tasks/skip-count` ve `POST /v1/news_sends/count`
`inbox` döner. `GET /v1/mail_tasks/{id}`: `channels`, `inbox` (metin),
`inbox_counts` (`written`, `skipped`). Sayılar gönderimde durur, öğeler
silinince de kalır. Kimin aldığı ve okuduğu hiçbir uçta yoktur. Panel
kanalı `GET /v1/mail_tasks/tracking-mode` ve
`GET /v1/news_sends/availability` yanıtındaki `inbox_available` ile gösterir.

**Öğenin türü.** `type` haberde `news.sent`, öteki gönderimde
`operator.send` (Mail onayından geçen de). Bunlar Bildirim türü olarak da tohumlanır (skynotify-frontend,
Template seed), ama öğe türün metnini değil gönderiminkini taşır ve yazılması
tohuma bağlı değildir: tohumsuz ortamda öğe aynen yazılır ve okunur, yalnız
panelin tür listesinde görünmez. İstemci tanımadığı türü genel simgeyle
göstermelidir.

**Kapatınca.** Yeni gönderim kutuyu isteyemez, "eksik kalanlara gönder" öğe
yazmaz (yalnız kutuya gitmiş gönderimde `400 send.inbox_not_enabled`). Önceden
zamanlanmış gönderim öğelerini yine yazar; istenmiyorsa iptal edilir. Onay
bekleyen istek kutusuz kalana kadar onaylanamaz.

## Kişinin kendi uçları

Yalnız kişinin kendi token'ı: yerelde doğrulanmalı (realm'in anahtarlarıyla
imza, `iss`, `exp`; istek başına Keycloak'a çağrı yok), `aud`'unda
`skynotify` olmalı (`V1_TOKEN_AUDIENCE_MODE`'dan bağımsız; yoksa `401`) ve kişi
token'ı olmalı (servis hesabı token'ı, `client_id` = `azp`:
`403 auth.person_required`). **Rol istemez**; `skynotify:access` konsolun
kapısıdır, kutunun değil. Hesap erişim kapısı (`ACCOUNT_ACCESS_GATE_MODE`)
`/v1`'deki gibi uygulanır. Hesap Merkezi BFF'inin ve sky-app'in token'larına
`aud=skynotify` Keycloak'ta eklenir.

| Uç | Ne yapar | Yanıt |
|---|---|---|
| `GET /v1/me/inbox?cursor=&limit=&archived=` | Kişinin öğeleri, yeniden eskiye | `200 {"items": [...], "next_cursor": "…" \| null}` |
| `GET /v1/me/inbox/counts` | Rozet | `200 {"unseen": n, "unread": n}` |
| `POST /v1/me/inbox/{id}/seen` | Görüldü | `200` öğe |
| `POST /v1/me/inbox/{id}/read` | Okundu (görüldü de olur) | `200` öğe |
| `POST /v1/me/inbox/{id}/unread` | Okunmadı (görüldü kalır) | `200` öğe |
| `POST /v1/me/inbox/{id}/archive` | Arşivle | `200` öğe |
| `POST /v1/me/inbox/read-all` | Arşivsiz bütün öğeleri okundu (ve görüldü) | `200 {"updated": n}` |
| `POST /v1/me/inbox/seen-all` | Arşivsiz bütün öğeleri görüldü | `200 {"updated": n}` |

Öğe:

```json
{
  "id": "…",
  "type": "event.reminder",
  "title": "Kodlama Gecesi yarın",
  "summary": "Saat 19.00",
  "link": "/events/evt-9",
  "created_at": "2026-10-21T09:00:00Z",
  "seen_at": null,
  "read_at": null,
  "archived_at": null
}
```

- **Bağlantısız öğe `"link": null` taşır** (boş metin değil, alan da eksik
  değil): her okuyan bunu kabul etmeli ve öğeyi bağlantısız göstermeli.
- **Sayfalama:** `limit` 1–100, varsayılan 50. Sıra `created_at`, eşitlikte
  `id`, ikisi de azalan; `next_cursor` sonraki sayfanın `cursor`'ıdır (opak),
  son sayfada `null`. Aynı anda yazılan öğeler de kaybolmaz, iki kez gelmez.
  Geçersiz `limit`/`archived` `400 inbox.invalid_query`, tanınmayan `cursor`
  `400 inbox.invalid_cursor`.
- **Arşiv:** `archived=exclude` (varsayılan), `include`, `only`. Arşivlenen
  öğe sayılara girmez; geri alma ucu yoktur.
- **İşaretler** sunucudadır ve kişinin bütün cihazlarında ortaktır. Var olan
  işaret ilk zamanını korur (`read` iki kez çağrılırsa `read_at` değişmez).
- **Sayılar:** `unseen` görülmemiş, `unread` okunmamış; ikisi de arşivliler
  ve süresi dolanlar hariç, `/counts` ikisini her zaman birlikte döner.
  **Rozetin varsayılanı `unseen`'dir** (Knock'un varsayılanı; Hesap Merkezi
  bunu gösterir, liste açılınca `seen-all` ile sıfırlanır). sky-app#45
  "okunmamış sayısı" istiyor: sky-app isterse `unread`'i gösterir, iki sayı
  da aynı uçtadır.
- **Başkasının öğesi** — ve var olmayan, süresi dolmuş, biçimsiz kimlik —
  `404 server.not_found`: öğenin varlığı sahibinden başkasına söylenmez.
- Yanıtlar `Cache-Control: no-store`.
- **Gerçek zamanlı yok** (ilk sürüm): uygulama açılışta ve push gelince,
  Hesap Merkezi sayfa açılışında çeker.

sky-app#45'teki istekler: liste → `GET /v1/me/inbox`, okunmamış sayısı →
`GET /v1/me/inbox/counts` (`unread`; rozet varsayılanı `unseen`), okundu → `POST /v1/me/inbox/{id}/read`,
hepsini okundu → `POST /v1/me/inbox/read-all`. Cihaz kaydı
`/v1/me/devices`'tadır ([`devices.md`](devices.md)). [Anlık bildirim gönderimi](push.md)
varsayılan olarak kapalıdır.

## Saklama ve silme

- Öğe en çok **90 gün** tutulur (`expires_at` = yazıldığı an + 90 gün, ya da
  bildirimin `expires_at`'i daha erkense o; veritabanında `CHECK`). Süresi
  dolan öğe o andan itibaren okunmaz, sayılmaz, işaretlenmez; kutu süpürmesi
  (`sweepInbox`, saatte bir, açılışta da) siler ve yalnız sayıyı loglar
  (`"event":"inbox_sweep"`).
- Hesap silme (`PUT /v1/account-erasures/{id}`) kişinin bütün
  öğelerini yaşına bakmadan siler (`inbox_items_deleted`) ve metni kişinin
  adını ya da adresini geçen başkalarının öğelerini de siler
  (`inbox_items_naming_deleted`). Ayrıntı:
  [`data-lifecycle.md`](data-lifecycle.md#account-erasure).
- Öğelerin içeriği hiçbir operatör ucunda görünmez; loglarda kişi, metin ve
  bağlantı yazılmaz.
- Elle gönderimin kutu metni gönderimde, içeriğiyle aynı süre durur
  ([`icerik-ve-saklama.md`](icerik-ve-saklama.md)); silinen kişiyi anıyorsa
  hesap silmede boşalır.

## Geri dönüş

Elle gönderimin göçleri (`20261223180000`–`20261223180200`) yalnız ekler: eski
imaj kutuyu okumaya ve yazmaya devam eder. Kutuya da giden gönderim eski
imajda yalnız postasıyla görünür. Bekleyen zamanlanmış gönderimi eski imaj
**postayla** gönderir, öğe yazmaz: imajı geri almadan önce kutuya gidenleri
iptal edin. Down göçü bu öğeleri siler. Yalnız kutuya gidecek taslak da eski
imajdan postayla gider ([`gonderim-taslagi.md`](gonderim-taslagi.md#göç-ve-geri-dönüş)).

Mail onayının göçü (`20261224100000`, `20261224100100`) `mail_approvals`'a
`channels` ve `inbox` ekler. Eski imaj ikisini de okumaz: kutuya da giden
isteği yalnız postayla, **yalnız kutuya gideni de postayla** gönderir. Yalnız
kutuya giden isteğin şablon değişkenleri sunulurken denetlenmez: eski imajda
onaylanırsa gruba boş alanlı posta gider. İmajı geri almadan önce, sırayla:

1. `MANUAL_INBOX_CHANNEL`'ı kapatın. Yeni istek kutuyu isteyemez; kutulu istek
   kutusu çıkarılmadan gönderilemez.
2. Kutuyu isteyen açık istekleri bulun (salt okur):

   ```sql
   SELECT id, state, channels, submitter_name, submitted_at, deadline_at
   FROM mail_approvals
   WHERE state IN ('pending', 'returned') AND 'inbox' = ANY (channels)
   ORDER BY deadline_at;
   ```

3. `pending` olanı onaylayan kapatır: reddeder ya da `channels: ["email"]` ile
   onaylar (posta değişkenleri eksikse ikincisi `422` alır, reddedilir). Sunan
   da geri çekebilir (`withdraw`).
4. `returned` olanı onaylayan kapatamaz, karar sunanındır: sunan geri
   gönderilen düzenlemeyi reddeder (`decline`) ya da `deadline_at`'e (geri
   gönderilişinden yedi gün sonra) kadar beklenir, istek kendiliğinden "süresi
   doldu" olur. Kabul edemez: kutu kapalıyken `409 send.inbox_not_enabled`
   alır.
5. 2. adımdaki sorgu satır döndürmeyince imajı geri alın.

Yeni imaja dönünce, kutuyu açmadan önce aynı sorguyu yeniden çalıştırın: eski
imajda yeniden sunulan istek önceki kanallarını ve kutu metnini taşır;
onaylayan `channels`'ı düzeltir. Down göçü yalnız kutuya giden bekleyen ve geri
gönderilmiş istekleri "süresi doldu" yapar, kimseye posta atmaz.

`20261021120000` expand'dir: eski imaj yeni tabloları okumaz. Ama eski imaj
`default_channels`'ındaki her kanalı e-posta sanar: `inbox`'lı bir tür varken
bu sürümden önceki bir imaja dönülürse o türün alıcıları kanal başına bir
e-posta alır, yalnız `inbox`'lı türün isteği hata verir. Dönmeden önce `inbox`'ı bütün türlerden çıkarın (`PUT` ile ya da
down migration, `docs/database-migrations.md`).

Bu korumayı içeren imajlar tanımadıkları kanalı (ör. `push`) e-posta saymaz,
atlar ve uyarı yazar
([`notifications.md`](notifications.md#kanal-seçimi-kişi-başına)); onlara
dönerken bu adım gerekmez. Korumayı içermeyen daha eski bir imaja dönmeden önce
`push` da `inbox` gibi bütün türlerden çıkarılır.
