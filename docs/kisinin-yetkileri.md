# Kişinin yetkileri: `/v1/me/access`

`GET /v1/me/access`, isteği yapan kişinin Notify'da ne yapabildiğini söyler.
Bir ekran hangi bölümü ve düğmeyi göstereceğine bu cevapla karar verir; token'ı
okumaz, token'ı hiç görmese de olur ([ADR 0059](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0059-authorization-follows-the-microsoft-model.md)).
Cevap bir izin değildir: her istek kendi ucunda yeniden denetlenir.

Kimlik zinciri uygulama içi kutununkiyle aynıdır ([`inbox.md`](inbox.md#kişinin-kendi-uçları)):
kişinin kendi token'ı, `aud`'unda `skynotify`; rol istenmez, hesap erişim kapısı
uygulanır. Parametresi yoktur, başkasının yetkisi sorulamaz. Yanıt
`Cache-Control: no-store` taşır.

```json
{
  "entry": "roles",
  "can": {
    "template.read": true, "template.write": false,
    "list.read": false, "list.write": false,
    "send.read": false, "send.read_content_views": false,
    "csv_download.read": false, "test_mail.read": false,
    "send.to_list": false, "send.to_people": false,
    "send.control_own": false, "send.control_any": false,
    "send.retry_own": false, "send.retry_any": false, "send.retry_uncertain": false,
    "news.prepare": false, "news.send": false,
    "approval.read_own": true, "approval.read_any": false,
    "approval.submit": true, "approval.submit_to_list": false, "approval.decide": false,
    "suppression.read": false, "suppression.read_bounces": false, "suppression.read_reactivations": false,
    "suppression.remove": false, "suppression.reactivate": false
  },
  "team_seat": null
}
```

Örnek, `skynotify:access` ve `skynotify:templates:read` taşıyan bir Lider'indir.

## `entry`: kişi nasıl giriyor

| Değer | Anlamı |
|---|---|
| `roles` | `skynotify:access` var; ne yapabildiği `can`'de |
| `team_seat` | `skynotify:access` yok ama core en az bir ekibin Lider'i olduğunu söylüyor: yalnız ekip postası ve kendi istekleri. `team_seat.teams` ekipleridir (`id`, `path`, `code`, `display_name`) |
| `none` | ikisi de değil; `can`'in hepsi `false`. Token başka bir SkyNotify rolü taşısa da `skynotify:access` olmadan sayılmaz |

`entry` `roles` iken `team_seat` `null`'dır ve kişinin ekip yönetip yönetmediği
hakkında bir şey söylemez, çünkü o zaman core'a sorulmaz. Ekipleri ve alıcı
sayılarını `GET /v1/me/team_audiences` verir.

## `can`

Anahtarların hepsi her zaman gelir.

| Anahtar | Ne |
|---|---|
| `template.read`, `template.write` | şablonları, sürümlerini ve bildirim türlerini okumak; yazmak, yayımlamak, arşivlemek |
| `list.read`, `list.write` | listeleri ve alıcılarını okumak; yazmak |
| `send.read` | gönderimleri, alıcılarını, içeriği, özeti ve kişi geçmişini okumak |
| `send.read_content_views` | hassas içeriği kimin açtığını okumak |
| `send.to_list`, `send.to_people` | listeye ve Forms kitlesine, kişilere onaysız göndermek; ikincisi [test postasını](test-postasi.md) da açar |
| `send.draft` | kendi [gönderim taslağını](gonderim-taslagi.md) yazmak: gönderebilen ya da onaya sunabilen kişi |
| `send.control_own`, `send.control_any` | duraklatmak, sürdürmek, iptal etmek: kendi gönderimini, herkesinkini |
| `send.retry_own`, `send.retry_any` | başarısızları yeniden denemek: kendi gönderiminde, herkesinkinde |
| `send.retry_uncertain` | postanın gitmiş olabileceği alıcıları da yeniden denemek |
| `news.prepare`, `news.send` | haberden gönderimi hazırlamak; göndermek |
| `approval.read_own`, `approval.read_any` | kendi onay isteklerini, herkesinkini okumak |
| `approval.submit`, `approval.submit_to_list` | kişilere ya da Forms kitlesine, listeye gönderimi onaya sunmak |
| `approval.decide` | onay isteğine karar vermek |
| `suppression.read` | bastırma listesini okumak |
| `suppression.read_bounces`, `suppression.read_reactivations` | geri dönüş oranını ve yumuşak retleri; geri alınan çıkışları okumak |
| `suppression.remove`, `suppression.reactivate` | geri dönen adresi listeden çıkarmak; abonelikten çıkışı geri almak |
| `csv_download.read` | CSV dosyasını kimin indirdiğini okumak |
| `test_mail.read` | test postasını kimin gönderdiğini okumak |

`_own` anahtarları gönderimin `sent_by`'ı kişinin kendisiyse geçerlidir. Kaydın
o anki durumu (arşivli liste, bitmiş gönderim) ve servisin açık kapalı
ayarları (ör. `GET /v1/news_sends/availability`) cevapta yoktur.

## Hatalar

| Yanıt | Ne zaman |
|---|---|
| `401 server.unauthorized` | token yok, geçersiz ya da SkyNotify için verilmemiş; ya da hesap erişim kapısı kişiyi engelliyor (kapalı ya da silinen hesap, [`account-access-gate.md`](account-access-gate.md)) |
| `403 auth.person_required` | servis hesabı token'ı, hangi rolü taşırsa taşısın |
| `503 team_mail.leadership_unavailable` (`Retry-After`) | kişinin `skynotify:access`'i yok ve core ekip yönetip yönetmediğini söylemedi. Bu "yetkin yok" demek değildir: istemci yeniden denemeyi önerir. Ekip postası uçları da aynı yanıtı verir |
| `503 server.service_unavailable` | token denetlenemedi (Keycloak'ın imza anahtarları okunamıyor) ya da hesap erişim kapısı kaynağından cevap alamadı (`Retry-After: 1`). Kişinin yetkisi hakkında bir şey söylemez |

## Cevap denetime nasıl bağlı

Her değer, işlemi koruyan fonksiyonun kendi cevabıdır; kural ikinci kez
yazılmaz. Uçların rol kuralları `internal/handlers/access_rules.go`'dadır ve hem
uç hem bu cevap oradan okur. Kaydın sahibine göre değişen kurallar
(`DirectSender`, `retriesEverySend`, `approvalCaller`) ile girişin kendisi
(`middlewares.EntryOf`) için de aynı fonksiyon çağrılır. Roller ham olarak
dönmez: dönseydi her ekran kuralları yeniden yazardı.

Testlerin denetlediği:

- `TestAccessAgreesWithTheRoutes`: her kişi türü için, kayıt okunmadan karar
  verilen her anahtarı onu temsil eden bir uçla karşılaştırır (`false` ise 403).
- `TestAccessAgreesOnARecord`: kayda göre karar verilen dört anahtarı
  (`send.control_any`, `send.retry_any`, `send.retry_uncertain`,
  `approval.read_any`) başkasının gönderimi ve başkasının isteği üzerinde
  uçlarıyla karşılaştırır.

Anahtar başına bir uç denenir. Aynı işlemin öteki uçlarını (ör. `template.write`
için arşivleme) test değil, ucun aynı kuralı kullanması bağlar: yeni uç
`access_rules.go`'daki kuralla korunur. `can`'e yeni anahtar ekleyen, testin
tablosuna onun ucunu da ekler; eklemezse test düşer.
