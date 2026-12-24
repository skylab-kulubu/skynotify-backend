# Cihaz kaydı: `/v1/me/devices`

Uygulama, kişinin telefonunu anlık bildirim için burada kaydeder, tazeler ve
siler. [Anlık bildirim kanalı](push.md) varsayılan olarak kapalıdır.
Yalnız `SKYNOTIFY_PUSH=on` modundaki işçi telefona gönderim yapabilir.

Kimlik zinciri uygulama içi kutununkiyle aynıdır ([`inbox.md`](inbox.md#kişinin-kendi-uçları)):
kişinin kendi token'ı, `aud`'unda `skynotify`; rol istenmez, servis token'ı
`403 auth.person_required` alır, hesap erişim kapısı uygulanır.

| Uç | Ne yapar | Yanıt |
|---|---|---|
| `PUT /v1/me/devices/{id}` | Yazar ya da tazeler; `last_seen_at` her seferinde yenilenir | `200` cihaz |
| `GET /v1/me/devices` | Kişinin cihazları, en son görülen önce | `200 {"items": [...]}` |
| `DELETE /v1/me/devices/{id}` | Siler; cihaz yoksa ya da başkasınınsa da aynı yanıt (başkasınınki silinmez) | `204` |

`id`, uygulamanın kurulum başına bir kez ürettiği UUID'dir.

```http
PUT /v1/me/devices/5a7e0c1e-3c55-4b1e-9a55-0d7c5a2f9b10
{"app": "skyapp", "platform": "ios", "token_kind": "fid", "token": "c1x…",
 "os_permission": "granted", "app_version": "0.2.0", "locale": "tr"}
```

| Alan | Değer |
|---|---|
| `app` | `skyapp` |
| `platform` | `ios`, `android` |
| `token_kind` | `fid` (Firebase Installation ID), `fcm_token` |
| `token` | 1–4096 görünür ASCII karakter |
| `os_permission` | `granted`, `provisional`, `denied`, `unknown` |
| `app_version` | en çok 64 görünür karakter; boş olabilir |
| `locale` | en çok 35 karakter (`tr`, `en-US`); boş olabilir |

```json
{"id": "5a7e0c1e-3c55-4b1e-9a55-0d7c5a2f9b10", "app": "skyapp", "platform": "ios",
 "os_permission": "granted", "app_version": "0.2.0",
 "created_at": "2026-12-19T09:00:00Z", "last_seen_at": "2026-12-19T09:00:00Z"}
```

Geçersiz istek `400 device.invalid`'dir; `params.field` yanlış alanın adıdır
(`id`: yoldaki kimlik, `body`: gövde beklenen JSON değil).

## Uygulama ne yapar

- Her girişten hemen sonra, her açılışta ve belirteç ya da sistem izni
  değişince `PUT` çağırır.
- Çıkışta önce süren `PUT`'un bitmesini bekler, kişinin token'ı hâlâ
  geçerliyken `DELETE` çağırır, sonra Firebase kaydını siler. `DELETE` başarısız
  olsa ya da oturum kendiliğinden düşse de Firebase kaydını siler; bağlantı
  yoksa bir sonraki açılışta, girişten önce.
- `id`'yi çıkışta silinmeyen ve telefon yedeğine girmeyen bir yerde saklar:
  yedekten kurulan ikinci telefon aynı `id`'yi taşırsa iki telefon tek kaydı
  paylaşır.

## Kurallar

- **Bir cihaz tek kişinindir.** Aynı `id` ya da aynı belirteç başka bir hesapla
  gelirse kayıt yeni kişiye geçer, eski kişide kalmaz. Böylece çıkışta silme
  ulaşmasa da telefona giren yeni kişi eskisinin bildirimini almaz.
- **Kişi başına en çok 10 cihaz.** 11.'de en uzun süredir görülmeyen silinir.
- **Belirteç kişisel veridir:** hiçbir yanıtta, hata metninde ya da günlük
  satırında yer almaz.

## Saklama ve silme

Tablo `device_registrations` (göç `20261219024500`). Bir kayıt şu durumlarda
silinir:

- çıkışta ya da kişi cihazı kaldırınca (`DELETE`);
- 270 gün görülmeyince: kutu süpürmesinin yanında (`sweepInbox`, açılışta ve
  saatte bir); günlüğe yalnız sayı yazılır (`"event":"device_sweep"`);
- hesap silinince (`device_registrations_deleted`).

## Geri dönüş

Göç yalnız yeni bir tablo ekler; önceki imaj onu okumaz, yazmaz. Tabloyu
düşüren `down` göçünden sonra kayıtlar, uygulamanın bir sonraki açılışında
yeniden oluşur.
