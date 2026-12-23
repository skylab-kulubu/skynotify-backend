# Gönderim taslağı

Yarım kalan gönderim formu sunucuda durur: kişi başka sekmede, başka cihazda
kaldığı yerden sürdürür. Taslak kendiliğinden gitmez, gönderim listesinde,
sayımda ve raporda görünmez.

## Kim

- Taslağı yalnız sahibi görür, değiştirir, siler ve gönderir. Başkasının taslağı
  yokmuş gibi `404` döner; yönetici rolü de açmaz.
- Yazmak: gönderebilen ya da onaya sunabilen kişi (`skynotify:mails:write`,
  `skynotify:mails:send` ya da `skynotify:templates:read`; `/v1/me/access`'te
  `send.draft`).
- Okumak ve silmek ek rol istemez. Gönderme yetkisi sonradan alınan kişi
  taslağını okur, ama gönderemez (`403`).
- Servis token'ının taslağı olmaz (`403 mail_task_draft.person_required`).

## Uçlar

Hepsi `/v1/mail_task_drafts` altında, yanıtlar `Cache-Control: no-store`.

| Uç | |
|---|---|
| `GET /` | kişinin taslakları, son yazılan üstte; kişileri ve değişkenleri olmadan (`recipient_count` ve `subject` var). En çok 50 olduğu için sayfa yok |
| `GET /{id}` | taslağın tamamı |
| `PUT /{id}` | yeni taslak (`201`) ya da var olanın yerine geçen yazma (`200`) |
| `DELETE /{id}` | taslağı siler (`204`) |
| `POST /{id}/send` | taslağı gönderir ya da zamanlar (`201`) |

`subject`, `Subject` değişkeninin metnidir (serbest duyurunun konusu): baştaki ve
sondaki boşluklar atılır, en çok 200 karakter; boşsa ya da metin değilse `null`.

### Yazma

```json
{
  "revision": 0,
  "template_id": "…",
  "mail_list_id": null,
  "recipients": [{"email": "deneme@example.com", "full_name": "Elif Kaya"}],
  "body_variables": {"Subject": "Bahar şenliği"},
  "tracking": true,
  "purpose": "duyuru",
  "category": "club:duyuru",
  "commercial_content_absent": true,
  "scheduled_at": null,
  "channels": ["email"],
  "inbox": null
}
```

- Kimliği istemci seçer (rastgele UUID). Yeni taslak `revision` `0` ile yazılır;
  sonraki her yazma okuduğu `revision`'ı gönderir ve yanıtta bir fazlasını alır.
  Yanıt o yazmanın kendisidir; hemen ardından yazan başka sekmeninki dönmez.
- Taslak bütün olarak yazılır: verilmeyen alan boşalır. Her alan boş olabilir;
  yalnız biçim denetlenir. Kitle ya bir liste veya gruptur (`mail_list_id`) ya da
  1–100 kişi (`recipients`), ikisi birden olmaz.
- Taslağın tanımadığı alan reddedilir (`400 validation.error`), sessizce
  düşürülmez: kaydedilmeyen bir alan, gönderimin istenenden başka bir şey olarak
  gitmesi demektir.
- `channels` ve `inbox` gönderim uçlarındaki gibidir ([`inbox.md`](inbox.md)) ve
  yazıldığı gibi saklanır; `channels` verilmezse yalnız e-posta. Kutu kanalı
  kapalıyken (`MANUAL_INBOX_CHANNEL`) kutuyu anan taslak yazılamaz
  (`400 send.inbox_not_enabled`).
- **İki sekme:** eski `revision` ile yazma `409 mail_task_draft.changed` alır
  (`params.revision` şimdiki), hiçbir şey ezilmez.
- **Kaybolan yanıt:** aynı yazma yinelenirse taslak zaten öyleyse olduğu gibi
  döner; ikinci taslak ya da sahte çakışma çıkmaz.
- Kişi başına en çok 50 taslak (`409 mail_task_draft.too_many`), taslak başına en
  çok 512 KB (`413 mail_task_draft.too_large`).

### Gönderme

`POST /{id}/send`, gövde `{"revision": 3}`, `Idempotency-Key` başlığı zorunlu.

- Gönderim, gönderme uçlarının yolundan geçer: liste ya da grup
  `POST /mail_tasks`, kişiler `POST /mail_tasks/single` (her kişiye ayrı
  gönderim, ya hepsi ya hiçbiri), `scheduled_at` varsa zamanlama uçlarının
  kurallarıyla ([`zamanlanmis-gonderim.md`](zamanlanmis-gonderim.md)). Amaç, kategori,
  takip ve tercih kuralları aynıdır; roller o an okunur.
- Kanallar da gönderme uçlarının kuralıyla okunur: `["inbox"]` taslağı posta
  kuyruğa almaz, şablon değişkeni de istemez. Kutu yalnız gruba gider; listeye ya
  da kişilere giden taslakta `400 send.inbox_needs_accounts`. Kanal taslak
  beklerken kapandıysa `400 send.inbox_not_enabled`: posta olarak da gitmez.
- Yanıt `{"tasks": [...]}`: listede bir, kişilerde taslaktaki sırayla birer
  gönderim.
- Taslak gönderimle aynı veritabanı işleminde silinir, bu yüzden iki kez
  gönderilemez. Gönderim reddedilirse taslak olduğu gibi kalır.
- Yanıt kaybolursa aynı `Idempotency-Key` ilk yanıtı yeniden verir
  (`Idempotent-Replayed: true`), hiçbir şey göndermez. Başka anahtar
  `409 mail_task_draft.sent` alır (`params.task_ids`). Anahtar başka taslakta
  kullanılamaz (`422 mail_task_draft.idempotency_key_reused`).
- Kimlik başkasının son 72 saatte gönderdiği bir taslağınsa gönderim `404` alır,
  hiçbir şey gitmez; taslak yeni bir kimlikle yazılıp gönderilir.
- Taslak yarım olabileceği için şablonun kullandığı bir değişken eksikse hemen
  gönderim de reddedilir (`400 schedule.variables_missing`, `params.missing`).
- Yalnız onaya sunabilen kişi taslağın içeriğini `POST /v1/mail_approvals` ile
  sunar, sonra taslağı siler.

| Neden gitmedi | |
|---|---|
| `422 mail_task_draft.incomplete` | şablon ya da kitle seçilmemiş (`params.missing`) |
| `422 mail_task_draft.template_unavailable` | şablon arşivlenmiş |
| `422 mail_task_draft.audience_unavailable` | liste arşivlenmiş ya da listede, grupta kimse yok |
| `400 schedule.too_soon` | taslak beklerken `scheduled_at` geçmiş |

Forms kitlesi ve ekip kitlesi taslakta tutulmaz: Forms kitlesi süresi dolan bir
anlık görüntüdür, ekip postası yalnız onaydan geçer.

## Saklama

- Taslak **30 gün** yazılmazsa silinir (`expires_at` = son yazma + 30 gün).
  Okumak süreyi uzatmaz. Alıcı adresleri ve metin taslakla birlikte gider.
- Gönderilen taslaktan geriye 72 saat yalnız kimliği, sahibi, `Idempotency-Key`
  ve yanıtı kalır; adres ve içerik kalmaz.
- İkisini de içerik süpürmesi siler (beş dakikada bir).
- **Hesap silme:** kişinin kendi taslakları silinir. Başkasının taslağından adresi
  çıkarılır; taslak yalnız ona gidecekse değişkenleri ve kutu metni de boşalır,
  yalnız biri onu anıyorsa o boşalır. Değişen taslağın `revision`'ı artar, açık kalmış sekme kişiyi geri
  yazamadan `409` alır ([`data-lifecycle.md`](data-lifecycle.md)).
- Yedekten dönüşte o andaki taslaklar geri gelir, gönderilmiş olanlar da; hiçbiri
  kendiliğinden gitmez.

## Göç ve geri dönüş

Göç (`20261223170000`) yalnız iki tablo ekler (`mail_task_drafts`,
`mail_task_draft_sends`). Eski imaj onları okumaz, uçlar onda `404` döner. Eski
imaj koşarken süpürme de durur; yeni imaj açılınca süresi dolanları siler. Down
göçü taslakları siler.

Kanal göçü (`20261223180300`) tabloya iki boş sütun ekler (`channels`, `inbox`).
Down göçü yalnız kutuya gidecek taslakları siler: sütun gidince posta olarak
giderlerdi. Sütunları okumayan bir imaja dönmek de aynı sonucu verir; önce down
göçü çalıştırılır ya da kutu kanallı taslaklar silinir.
