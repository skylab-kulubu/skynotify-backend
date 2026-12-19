# Anlık bildirim kanalı: `push`

Bir Bildirim türünün kanallarında `push` varsa `POST /v1/notifications`, kişinin
kayıtlı her telefonu ([`devices.md`](devices.md)) için bir teslim satırı yazar
(`push_deliveries`). **Bu sürümde gönderen yoktur:** satırlar yazılır, telefona
bir şey gitmez.

## Bayrak: `SKYNOTIFY_PUSH`

| Değer | Ne olur |
|---|---|
| `off` (varsayılan) | Teslim satırı yazılmaz, istek başarısız olmaz; `push`'lu türün alıcıları `push_off` sayılır. E-posta ve kutu değişmez |
| `validate` | Satırlar yazılır; gönderen geldiğinde FCM'e yalnız denetletir, telefonda bir şey görünmez |
| `on` | Satırlar gönderilmek üzere yazılır |

Başka bir değer açılışı durdurur. Gönderen yayınlanana kadar `off` kalır; açık
olursa satırlar süreleri dolunca kapanır.

SkyNotify her teslimin modunu satırı yazarken kaydeder. Mod sonradan
değiştirilemez. Bayrağı değiştirmek ve aynı `Idempotency-Key` ile yeniden
denemek eski teslimlerin modunu etkilemez.

Gönderen yalnız kendi moduyla eşleşen satırları alabilir. `validate` ile
yazılmış bir satır, bayrak `on` olsa bile telefona gönderilemez. `on` satırı
`validate` modunda bekler. Aynı mod dönmezse teslimin süresi dolar.
Modu kaydetmeyen eski sürümlerin yazdığı satırlar hiçbir modda alınmaz.
Süpürücü süresi dolanları `expired` olarak kapatır.

## Kime gider

- **Yalnız `allowed_channels`'ında `push` olan kişiye, tür zorunlu olsa da.**
  Alan hiç gönderilmediyse push gitmez. E-posta ve kutunun kuralı aynı kalır
  ([`notifications.md`](notifications.md#kanal-seçimi-kişi-başına)).
- `push` kanalı için `inbox` da gerekir. Eksikse istek
  `400 notification_type.push_requires_inbox` ile reddedilir.

`channels.push`: `queued` en az bir telefonuna satır yazılan kişiler, `failed`
kutu metni render edilemediği için bir şey almayanlar, `skipped`:

| Neden | Ne zaman |
|---|---|
| `push_off` | `SKYNOTIFY_PUSH=off` |
| `not_allowed` | `allowed_channels`'ta `push` yok ya da alan gönderilmedi |
| `no_device` | Kayıtlı telefonu yok |
| `permission_denied` | Telefonlarının hiçbirinde bildirim izni yok |
| `unknown_person` | Keycloak'ta kişi yok |
| `disabled` | Hesap Keycloak'ta kapalı veya SkyNotify'da engelli |
| `directory_unavailable` | Yalnız push için gereken kişi sorgusuna Keycloak yanıt vermedi |

SkyNotify, hesap engelini cihazlarla birlikte kontrol eder. Silme engeli olan
kişi, son cihazı silinmiş olsa da `disabled` sayılır. Push için Keycloak'a
yalnız engeli olmayan, izinli ve bildirimi gösterebilecek telefonu olan kişi
sorulur. E-posta için yapılan sorgunun yanıtı varsa aynı yanıt kullanılır.

Teslimi yazarken SkyNotify hesap engeline, telefonun sahibine ve iznine
yeniden bakar. Bu sırada değiştirilen ya da silinen bir telefonu beklemeden
atlar. Hesabı engellenen kişi `disabled`, kalan telefonlarının tümünde izni
kapanan kişi `permission_denied`, telefonu kalmayan kişi `no_device` sayılır.

Yalnız push için gereken sorgu başarısız olursa o kişinin telefon bildirimi
atlanır. E-posta, kutu ve diğer alıcıların bildirimleri devam eder. Yanıtta
`channels.push.skipped.directory_unavailable` yalnızca kişi sayısını verir.
Aynı `Idempotency-Key` ile tekrarda bu sonuç döner, sorgu yenilenmez.

E-posta adresi için gereken sorgu başarısız olursa hiçbir şey kaydedilmez.
Çağıran `503 notification.directory_unavailable` yanıtından sonra aynı
anahtarla yeniden deneyebilir.

## Teslim satırı

Bildirimin kendi işleminde yazılır. Aynı `Idempotency-Key` ikinci satır yazmaz.

| Alan | Değer |
|---|---|
| `delivery_mode` | Yazıldığı andaki `validate` ya da `on`. Eski sürümlerin yazdığı satırlarda `NULL` |
| `title` | Alıcının kutu öğesindeki başlık |
| `body` | Alıcının kutu öğesindeki `summary` alanından en çok 240 karakter |
| `data` | `type`, `inbox_id` ve etkinlik mesajı dışında varsa `link`. Hepsi metin |
| `expires_at` | 3 gün ya da bildirimin `expires_at`'i, hangisi erkense |
| `status` | `pending`, sonra `sent`, `validated`, `failed` (`error_code`) ya da `expired` |

### Etkinlik mesajı (`event.message`)

Telefon bildiriminin başlığında önce etkinliğin adı, ardından düzenleyicinin
yazdığı konu yer alır. Örneğin “GECEKODU 2026: Atölye 15 dakika geç başlayacak”.
SkyNotify kutu başlığını (en çok 200 karakter) olduğu gibi kullanır.

Başlığın altında mesaj düz metin olarak görünür. Kuyruktaki gövde en çok
240 karakterdir. Daha uzun mesajlarda ilk 239 karakterin sonundaki boşluklar
kaldırılır ve `…` eklenir. Gövde boşsa yalnız başlık görünür. Önizlemeler
açıksa başlık ve mesaj kilit ekranında da okunabilir.

`data` yalnızca `type` (`event.message`) ve alıcının kutu öğesinin kimliğini
(`inbox_id`) taşır. Mesajın tamamı kutuda ve e-postada kalır.

FCM için hazırlanan JSON isteğinin tamamı 4096 baytı aşarsa SkyNotify
başlığı ve `data` alanını korur. Mesajın başından, Unicode karakterleri
bölmeden, sondaki boşluklar temizlenip `…` eklendiğinde isteğe sığan en uzun
metni alır. Aynı önizlemeyi `notification.body` ve iOS'ta
`apns.payload.aps.alert.body` alanlarına yazar. Hiçbir önizleme sığmazsa
yalnız başlık görünür. Gövdesiz istek de sığmazsa hata döner. Diğer bildirim
türlerinde 4096 baytı aşan istekler doğrudan hata verir.

Bildirime dokunulduğunda uygulama, oturumdaki kişinin erişim belirteciyle
[`POST /v1/me/inbox/{inbox_id}/read`](inbox.md#kişinin-kendi-uçları) çağrısı
yapar. `200` yanıtındaki `title` ve `summary` ile mesajı açar. Aynı yanıttaki
`link` ile kullanıcı isterse etkinliğe geçer. Öğe silinmişse, süresi dolmuşsa
veya başka bir hesaba aitse yanıt `404` olur ve uygulama içerik göstermez.

## Telefon el değiştirirse

Telefona başka bir hesap girince ya da kayıt silinince eski kişinin bekleyen
satırları da silinir. **Gönderen ayrıca, teslimden hemen önce cihazın o anki
`user_id`'sini okur; satırın `user_id`'siyle aynı değilse göndermez, satırı
kapatır.**

## Saklama ve silme

Kutu süpürmesiyle birlikte (`sweepInbox`, açılışta ve saatte bir; günlüğe yalnız
sayılar, `"event":"push_sweep"`):

- süresi dolmuş bekleyen satır `expired` olur (o an gönderilmekte olan kalır);
- sonucu yazılmış satır 7 gün sonra silinir.

Hesap silme, kişinin satırlarını ve metni onu adıyla ya da adresiyle anan
satırları siler (`push_deliveries_deleted`).

**Yedekten dönüş:** eski döküm, çıkışta silinmiş ya da başka hesaba geçmiş bir
telefonu eski kişiye geri getirir. Dönüşten sonra, push açılmadan önce
`device_registrations` boşaltılır (teslim satırları da onunla gider); uygulamalar
bir sonraki açılışta yeniden kaydolur.

## Geri dönüş

Bayrağı `off` yapıp tüm görevleri yeniden başlatmak yeni satır yazmayı keser.
Eski imaja dönerken teslim modu sütunu yerinde kalır. Bu sütunu ekleyen
[`20261220130000` göçünü geri almak](database-migrations.md#teslim-modu)
satırları korur, ancak hangi modda yazıldıkları bilgisi kaybolur.

`push` kanalını tanımayan bir sürüme dönmeden önce `push` bütün türlerden
çıkarılır. Tanınmayan kanalı atlayan bir imajda çıkarılmasa da ikinci
e-posta gitmez ([`inbox.md`](inbox.md#geri-dönüş)). `20261220120000` göçünü
geri almak `push`'u türlerden çıkarır ve teslim tablosunu düşürür.
