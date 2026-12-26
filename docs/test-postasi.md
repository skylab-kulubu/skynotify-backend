# Test postası

Henüz yapılmamış bir gönderimin postasını, göndereni gerçek bir posta
kutusunda görsün diye en çok 5 adrese gönderir. Gönderim değildir: gönderim
listesinde, sayımda, raporda, dosyada ve kişinin geçmişinde görünmez, takip
edilmez.

## Uç

`POST /v1/mail_tasks/test`, `skynotify:mails:send` ya da
`skynotify:mails:write` ile (kişiye posta gönderenin kuralı;
`/v1/me/access`'te `send.to_people`). Servis token'ı alamaz.

```json
{
  "template_id": "…",
  "template_version_id": null,
  "body_variables": {"Subject": "Bahar şenliği"},
  "sample_recipient": {"full_name": "Elif Kaya", "email": "elif@example.com"},
  "recipients": ["deneme@example.com"],
  "purpose": "duyuru",
  "category": "club:duyuru",
  "commercial_content_absent": true
}
```

| Alan | |
|---|---|
| `template_id` | zorunlu |
| `template_version_id` | gönderilecek sürüm, taslak da olur; verilmezse yayındaki sürüm |
| `body_variables` | gönderiminki |
| `sample_recipient` | postanın kime yazılmış gibi görüneceği (`FullName`, `Email`); ona posta gitmez. Verilmezse çağıran kişi |
| `recipients` | 1–5 adres; ikinci kez yazılan adrese bir posta gider |
| `purpose`, `category`, `transactional_statement`, `commercial_content_absent` | gönderiminki, tek postanın kurallarıyla ([`amac-riza-ve-cikis.md`](amac-riza-ve-cikis.md)) |

Yanıt `201`:

```json
{
  "queued": 1,
  "remaining": 19,
  "recipients": [
    {"queued": true, "skip_reason": null},
    {"queued": false, "skip_reason": "suppressed"}
  ],
  "missing": ["Heading"]
}
```

`recipients` istekteki sırayladır, adresi tekrarlamaz. `remaining` kişinin bu
saat içinde kalan hakkıdır. Hiçbir adrese gitmeyen test de `201` döner ve
haktan sayılır.

`missing` postanın eksik alanlarıdır: konunun ya da HTML'in kullandığı ama
`body_variables`'ta olmayan ya da `null` olan, bir de Zorunlu olup boş
bırakılan. Test yine gider, yerleri boş çıkar. Aynı gönderim zamanlanırsa bu
alanlar yüzünden reddedilir (`400 schedule.variables_missing`). Eksik yoksa
`[]`.

| `skip_reason` | |
|---|---|
| `duplicate` | adres istekte daha önce geçti |
| `reserved_domain` | örnek ve deneme için ayrılmış alan adı |
| `suppressed` | bastırma listesinde |
| `unsubscribed` | duyuru akışından çıkmış |
| `opted_out`, `inactive`, `ambiguous` | core'un tercih yanıtı ([`amac-riza-ve-cikis.md`](amac-riza-ve-cikis.md)) |
| `no_consent` | tanıtım postası ve adresin tanıtım izni yok |

| Hata | |
|---|---|
| `400 validation.error` | adres yok, 5'ten çok ya da bozuk. Hangi adres olduğu yazılmaz |
| `400 mail_task.*` | amaç kuralları, tek postanınki gibi |
| `403 server.forbidden` | gönderme izni yok |
| `403 mail_test.people_only` | servis token'ı |
| `404 server.not_found` | şablon yok ya da arşivde |
| `404 mail_test.version_unavailable` | şablonun böyle bir sürümü yok ya da atılmış |
| `422 mail_test.content_invalid` | posta üretilemiyor; `params.error` nedeni |
| `429 mail_test.rate_limited` | saatlik sınır; `Retry-After`, `params.limit` |
| `503 mail_task.preference_unavailable` | core yanıt vermedi, hiçbir şey gitmedi; `Retry-After` |

## Ne gider

- Örnek alıcının alacağı posta: konusu, gövdesi, amacının gönderen kutusu.
  Konunun başında `[TEST]` vardır.
- Çıkış bağlantısı örnektir: gönderimin postasında bağlantı olacaksa aynı
  yerde, aynı metinle durur ve tercihler sayfasını açar, kimseyi çıkarmaz.
  Yalnız gövdededir; `List-Unsubscribe` başlığı yoktur, çünkü posta istemcisi
  başlıktaki bağlantıyı alıcı adına çağırır.
- Posta önce üretilir, sonra bir şey yazılır: üretilemeyen postadan kimseye
  gitmez.

## Kime gitmez

Bastırma listesindeki ve duyuru akışından çıkmış adrese, şablon ve amaç ne
olursa olsun gitmez; duyuru testi, gönderimin kendisi gibi, o türü çıktıktan
sonra Hesap Merkezi'nde kendisi açmış kişiye gider. Gerçek gönderimde bu kurallara girmeyen işlem ve hesap
postası testte girer, çünkü test alıcının kendi işlemi değildir. core'un
tercihi ve tanıtım izni gönderimdeki gibi uygulanır. Hesapsız alıcının duyuru
rızası aranmaz: adresi gönderen elle yazmıştır. Dağıtıcı satırı alırken
bastırma listesi dışında hepsine yeniden bakar.

## Sınır ve kayıt

- Kişi başına son bir saatte en çok 20 test. Sayaç veritabanındadır, bütün
  süreçler için tektir ve haber gönderiminin denemesiyle
  (`POST /v1/news_sends/test`) ortaktır.
- Her test `mail_test_sends`'e yazılır: kim, ne zaman, hangi şablon sürümü,
  kaç adres, kaçına gitti. Adres yazılmaz. Saklaması ve hesap silme:
  [`data-lifecycle.md`](data-lifecycle.md).
- `GET /v1/mail_test_sends` kayıtları yeniden eskiye listeler (`kind`: `send`
  ya da `news`, `from`, `to`, `_start`, `_end`; `X-Total-Count`). Yalnız
  `skynotify:audit:read` okur, `skynotify:mails:read` yetmez
  (`/v1/me/access`'te `test_mail.read`).
- Günlükte yalnız sayılar ve kimlikler vardır (`mail_test_queued`).
- Kuyruktaki satır, postanın gidip gitmediği belli olunca boşaltılır
  (`erase_after_send`): adres ve içerik kalmaz. Bu yüzden testin sonradan dönen postası adresi bastırma
  listesine eklemez.
- Test satırları kuyruğun şerit uzunluklarında ve gönderim bütçesinde
  sayılır: relay'e giden gerçek postadır.
- Bu özellikten önceki haber denemeleri işaretli değildir, listede durur.
- Göç (`20261223150000`) yalnız ekler. Eski imaj test postalarını listede
  gösterir ve bekleyen duyuru testini göndermez (`unsubscribe_missing`).
