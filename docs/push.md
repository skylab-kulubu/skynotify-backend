# Anlık bildirim kanalı (`push`)

**Gönderim varsayılan olarak kapalıdır.** Kanal açıkken
`POST /v1/notifications` her uygun [cihaz](devices.md) için
`push_deliveries` tablosuna bir satır yazar. İşçi bu satırları Firebase Cloud
Messaging (FCM) HTTP v1 üzerinden işler. API yanıtındaki `queued`, kuyruğa
alınan kişi sayısıdır. Telefonun bildirimi gösterdiğini doğrulamaz.

## Çalışma modları

| `SKYNOTIFY_PUSH` | Ne olur |
|---|---|
| `off` veya boş | FCM ayarları okunmaz, teslim yazılmaz, işçi başlamaz. Alıcılar `push_off` sayılır. E-posta ve kutu değişmez |
| `validate` | İşçi FCM'e gerçek bir istek gönderir. `validate_only=true` telefona teslimi önler. Başarılı sonuç `validated` olur |
| `on` | İşçi telefona teslim için FCM'e gönderir. FCM kabul ederse sonuç `sent` olur |

**`MAIL_SENDER=paused` her iki etkin modda da işçinin başlamasını önler.** API seçili
modda teslim yazmaya devam eder. Duraklatma kalkınca işçi yalnız süresi
geçmemiş ve kendi modundaki satırları alır. Duraklatma sırasında da açılış
ayarları doğrulanır ve süpürücü çalışır.

SkyNotify her teslimin modunu satırı yazarken kaydeder. Mod sonradan
değiştirilemez. Bayrağı değiştirmek ve aynı `Idempotency-Key` ile yeniden
denemek eski teslimlerin modunu etkilemez.

İşçi yalnız kendi moduyla eşleşen satırları alabilir. `validate` ile
yazılmış bir satır, bayrak `on` olsa bile telefona gönderilemez. `on` satırı
`validate` modunda bekler. Aynı mod dönmezse teslimin süresi dolar.
Modu kaydetmeyen eski sürümlerin yazdığı satırlar hiçbir modda alınmaz.
Süpürücü süresi dolanları `expired` olarak kapatır.

## Ayarlar ve açılış koşulları

`validate` ve `on` için iki ayar gerekir. Geçersiz mod, eksik veya bozuk ayar
açılışı durdurur. Hata mesajında yalnız ilgili değişkenin adı ve neden yer alır.

| Değişken | Beklenen değer |
|---|---|
| `SKYNOTIFY_FCM_PROJECT_ID` | Uygulamaların kullandığı Firebase projesinin metin kimliği |
| `SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON` | Aynı projede yalnız mesaj gönderme yetkili servis hesabının ham JSON'u veya standart Base64 karşılığı. Sır OpenBao'da, dağıtım ayarında yalnız başvurusu tutulur |

Başlangıçta doğrulama yereldir. `/ready` Firebase'i sorgulamaz. İşçi bir
teslim aldığında yetkilendirme için gereken erişim belirtecini alır ve
süresinin son dakikasında, bir sonraki denemeden önce yeniler.

**SkyApp için gerçek gönderim henüz açılmadı.** Mobile Lab'in iOS ve Android
için kullanılan projeyi, sahiplerini ve erişim politikasını teyit etmesi
bekleniyor. Bu teyitten önce yeni proje veya hesap açılmamalı. Bireysel App
Store hesabının sahibi yalnız SkyApp için üretim APNs anahtarını kendisi
oluşturup doğrulanan Firebase projesine doğrudan yükleyecek. Bu anahtar
paylaşılmaz ve SkyNotify'a verilmez. Yükleme ve cihaz teslimi doğrulanmadı.

Açılıştan önce cihaz kayıtlarını, tercihleri, bildirim türlerini ve gizlilik
bilgilendirmelerini doğrulayın. Önce yalıtılmış deneme ortamında kontrollü
veriyle `validate` sonucunu inceleyin. Gerçek cihaz denemesi için ayrıca
iOS ve Android sürümlerinin hazır olması ve gönderim izni gerekir. Deneme
ortamında kullanılan proje ve hedefleri canlı ayarlarla karıştırmayın.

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
| `title` | Alıcının kutu öğesindeki başlık, baştaki ve sondaki boşluklar olmadan |
| `body` | Alıcının kutu öğesindeki `summary` alanından, baştaki ve sondaki boşluklar çıkarıldıktan sonra en çok 240 karakter |
| `data` | `type`, `inbox_id` ve etkinlik mesajı dışında varsa `link`. Hepsi metin |
| `expires_at` | 3 gün ya da bildirimin `expires_at`'i, hangisi erkense |
| `status` | `pending`, sonra `sent`, `validated`, `failed` (`error_code`) ya da `expired` |

### Etkinlik mesajı (`event.message`)

Telefon bildiriminin başlığında önce etkinliğin adı, ardından düzenleyicinin
yazdığı konu yer alır. Örneğin “GECEKODU 2026: Atölye 15 dakika geç başlayacak”.
Kutu şablonu etkinlik adının ilk 118 Unicode karakterini, `: ` ayırıcısını
ve en çok 80 karakterlik konuyu birleştirir. SkyNotify bu başlığı
(en çok 200 karakter) olduğu gibi kullanır.

Başlığın altında mesaj düz metin olarak görünür. Kuyruktaki gövde en çok
240 karakterdir. Başlığın ve mesajın başındaki ve sonundaki boşluklar, satır
sonları dahil, telefona gitmez. Daha uzun mesajlarda ilk 239 karakterin
sonundaki boşluklar da kaldırılır ve `…` eklenir. Gövde boşsa yalnız başlık
görünür. Önizlemeler açıksa başlık ve mesaj kilit ekranında da okunabilir.

`data` yalnızca `type` (`event.message`) ve alıcının kutu öğesinin kimliğini
(`inbox_id`) taşır. Mesajın tamamı kutuda ve e-postada kalır.

Hedef, JSON kaçışları ve iOS'taki ikinci metin dahil istek 4096 baytı aşarsa SkyNotify
başlığı ve `data` alanını korur. Mesajın başından, Unicode karakterleri
bölmeden, sondaki boşluklar temizlenip `…` eklendiğinde isteğe sığan en uzun
metni alır. Aynı önizlemeyi `notification.body` ve iOS'ta
`apns.payload.aps.alert.body` alanlarına yazar. Hiçbir önizleme sığmazsa
yalnız başlık görünür. Gövdesiz istek de sığmazsa teslim `payload_too_large`
ile kapanır. Diğer türlerde 4096 bayt aşılırsa aynı hata doğrudan verilir.
Bu kısaltma kuyruk satırını ve kutu metnini değiştirmez.

Bildirime dokunulduğunda uygulama, etkin oturumla
[`POST /v1/me/inbox/{inbox_id}/read`](inbox.md#kişinin-kendi-uçları) çağrısı
yapmalıdır. Mesajı yalnız aynı oturumda alınan `200` yanıtındaki öğenin
kimliği ve türü bildirimle eşleşiyorsa açmalıdır. Tam metin `title` ve
`summary` alanlarından gelir. Kullanıcı isterse aynı yanıttaki `link` ile
etkinliğe geçebilir. Oturum değişirse uygulama eski yanıtı atmalıdır.
Eşleşme yoksa, oturum değiştiyse veya öğeye erişilemiyorsa (`401` ve `404`
dahil) uygulama eski içeriği ekrandan ve önbellekten temizlemeli, etkinliğe
yönlendirmemelidir.

## Teslim, süre ve yeniden deneme

İşçi her seferinde tek bir satırı bir dakikalığına kiralar. `fid` kaydı
FCM'in `message.fid` alanına, `fcm_token` kaydı `message.token` alanına gider.
Her istekte yalnız bir hedef vardır. İşçi her denemede kalan süreyi kullanır.
Son tarih, satırın yazılmasından üç gün sonrası ile kutu öğesinin son
tarihinden erken olanıdır. Android'de işçi son denetimden sonra `ttl`
değerini kalan tam saniyeye indirir. iOS'ta `apns-expiration` ilk gövde
hazırlanırken hesaplanan mutlak bitiş zamanıdır. Yalnız o anda bir saniyeden
az kalmışsa sıfır yazılır. İşçi süre dolduktan sonra yeni istek başlatmaz.

| Yanıt veya durum | İşçinin kararı |
|---|---|
| HTTP 200 | Moda göre `validated` veya `sent` |
| HTTP 404 ve FCM'in `UNREGISTERED` kodu | `unregistered` sayılır. Yalnız `on` modunda, aşağıdaki denetimlerden geçen kayıt kaldırılabilir |
| iOS için HTTP 401 ve `THIRD_PARTY_AUTH_ERROR` | `failed` ve ayrı Apple hata sayacı. APNs ayarını hesap sahibiyle kontrol edin |
| HTTP 400 veya 403 | `failed`, hata kodu `fcm_rejected`. Cihaz kaydı korunur |
| HTTP 429, 500, 503 veya bağlantı hatası | Kalan süre elverirse yeniden denenir, hata kodu `fcm_retry` |
| Erişim belirteci alınamadı veya yetkilendirme hazırlanamadı | FCM'e istek gitmez. Kalan süre elverirse yeniden denenir, hata kodu `fcm_auth_unavailable`. Ayrı sayaç ve uyarı |
| Diğer yanıtlar, düz 401 ve 404 dahil | `failed`, hata kodu `fcm_unknown`. Cihaz kaydı korunur |

İlk bekleme 30 saniyedir, her denemede iki katına çıkar ve 10 dakikada
durur. Daha uzun bir `Retry-After` değeri önceliklidir. 429 için alt sınır
60 saniyedir. İşçi bu süreye en çok dörtte biri kadar rastgele süre ekler.
Sonraki deneme son tarihe yetişmeyecekse satır `expired` olur.

Yanıt kaybolursa FCM önceki isteği almış olabilir. Yeniden denemelerde aynı
bildirim kimliği Android'de `tag`, iOS'ta `apns-collapse-id` olarak kullanılır.
Bu, tekrar görünme olasılığını azaltır. Tek gösterim garantisi yoktur.
Android'de `collapse_key` gönderilmez. iOS rozeti görülmemiş kutu öğelerini
sayar. `thread-id` etkinlik mesajı için `event_messages`, diğer türler için
etkinlik kimliğidir. Bağlantı `/events/{uuid}` değilse ve bildirimin kaynağı
bir etkinlik değilse türün kanal adı (`event_updates`, `event_reminders`)
kullanılır. Bozuk ya da birbiriyle çelişen etkinlik kimliği `invalid_input`
ile kapanır. `apns-collapse-id` her durumda bildirimin kendi kimliğidir.

## Telefon el değiştirirse

Hesap değişince veya kayıt silinince eski kişinin teslimleri de silinir.
İşçi gönderimden önce Keycloak'tan alıcının hâlâ etkin olduğunu doğrular.
Kuyruğa yazılırken alınan yanıtı tekrar kullanmaz. Geçici sorgu hatasında
FCM'e göndermez, süre elveriyorsa yeniden dener. Bu sorgu `/ready` denetiminin
parçası değildir.

İşçi yetkilendirmeden sonra ve istek hazırlandığında cihaz sahibini, izin ve
hesap engelini, kutu öğesini, hedefi, süreyi ve kirayı yeniden kontrol eder.
Sahip uyuşmuyorsa göndermez. Aynı cihazın kaydı yenilenmişse eski istekle
devam etmez. Son denetimle ağ isteği arasında kısa bir yarış aralığı kalır.
İstemci çıkışta kaydı silmeli ve bildirimi açarken kutu öğesini yalnız
geçerli oturumla okumalıdır.

İşçi cihaz silmek için HTTP 404 yanıtının `error.details` alanında
`@type=type.googleapis.com/google.firebase.fcm.v1.FcmError` türünde
`errorCode=UNREGISTERED` kaydı arar. Silmeden önce teslimin hâlâ aynı
denemeye ait olduğunu ve kiranın geçerli kaldığını denetler. Cihaz, sahip,
platform, hedef türü, hedef değeri ve son kayıt zamanı da eşleşmelidir.
Silme, o cihazın teslim satırlarını da kaldırır.

## İzleme ve yerel test

Kabın içinden erişilen `GET /v1/metrics`, `validate` ve `on` modlarında
şu ölçümleri sunar. `off` modunda bu seriler yayımlanmaz.

| Ölçüm | Nasıl okunur |
|---|---|
| `skynotify_push_pending` | Geçerli modda süresi dolmamış bekleyen satırlar. Kiradakiler ve tekrar sırasındakiler dahil |
| `skynotify_push_oldest_pending_age_seconds` | Aynı kümedeki en eski satırın saniye cinsinden yaşı. Kuyruk boşsa sıfır |
| `skynotify_push_deliveries_total{result="…"}` | İşçinin kaydettiği sonuçlar. `sent`, `validated`, `retry`, `failed`, `expired`, `unregistered`, `refused` |
| `skynotify_push_apple_auth_errors_total` | Apple kimlik hataları. Bunlar ayrıca `failed` içinde sayılır |
| `skynotify_push_fcm_auth_unavailable_total` | Yetkilendirme hazırlanamadığı için FCM'e gidemeyen denemeler. Bunlar ayrıca `retry` ya da `expired` içinde sayılır |

Kuyruk sorgusu başarısızsa o okumada iki kuyruk ölçümü de yayımlanmaz.
Sayaçlar süreç başınadır. Süpürücünün kapattığı satırlar işçi sayaçlarına
girmez. Kişi, cihaz adresi ve mesaj içeriği ölçümlere veya günlüklere eklenmez.

İşçi, iOS için doğrulanmış `401 THIRD_PARTY_AUTH_ERROR` sonucunu `failed`
olarak kaydettiğinde Apple hata sayacını her defasında artırır. İlkinde hemen
`event=push_apple_auth_error` içeren sabit bir `WARN` kaydı yazar. Aynı işçi
bir sonraki uyarıyı en erken beş dakika sonra yeni bir hata kaydedildiğinde
yazar. Kira kaybında, veritabanı hatasında, genel 401 yanıtında veya Android
tesliminde bu uyarı verilmez.

Erişim belirteci alınamadığında veya yetkilendirme hazırlanamadığında işçi
sonucu kaydedince `skynotify_push_fcm_auth_unavailable_total` sayacını artırır
ve `event=push_fcm_auth_unavailable` içeren sabit bir `WARN` kaydı yazar. Bu
uyarı da işçi başına en çok beş dakikada bir yazılır. Kayıtta servis hesabı,
belirteç veya Google'ın yanıtı yer almaz. Servis hesabını, anahtarın
geçerliliğini ve `oauth2.googleapis.com` erişimini kontrol edin.
Harici bir alarm kurulmadı.

Yerel testlerde `TestPushConfigLazyProvider` iki modu bellek içi taşıyıcıyla,
`TestPushStartupGates` kapalı ve duraklatılmış başlangıcı,
`TestPushStopsAtSignalBeforeMailerDrain` ise kapanış sırasını sınar.
Bu testler gerçek Firebase, APNs veya telefon teslimini doğrulamaz.

`SIGTERM` veya `SIGINT` geldiğinde işçi yeni satır almayı hemen bırakır
ve devam eden isteği keser. Kesinleşmiş sonucu yazmak için kalan kira
içinde en çok üç saniye kullanır. Yarım kalan iş, kira dolduğunda yeniden
alınabilir. Posta işçisi aynı anda durmaya başlar. İkisi de
[ortak kapanış süresini](health-and-shutdown.md#shutdown) kullanır.

## Saklama ve silme

Kutu süpürmesiyle birlikte (`sweepInbox`, açılışta ve saatte bir; günlüğe yalnız
sayılar, `"event":"push_sweep"`):

- süresi dolmuş bekleyen satır `expired` olur (o an gönderilmekte olan kalır);
- sonucu yazılmış satır 7 gün sonra silinir.

Hesap silme, kişinin satırlarını ve metni onu adıyla ya da adresiyle anan
satırları siler (`push_deliveries_deleted`).

**Yedekten dönerken** `MAIL_SENDER=paused` ve `SKYNOTIFY_PUSH=off` kullanın.
Eski döküm, çıkışta silinmiş ya da başka hesaba geçmiş bir telefonu eski
kişiye geri getirebilir. Push açılmadan önce `device_registrations` boşaltılır.
Teslim satırları da silinir. Uygulamalar bir sonraki açılışta yeniden kaydolur.

## Geri dönüş

Bayrağı `off` yapıp tüm görevleri yeniden başlatmak yeni satır yazmayı ve
gönderimi durdurur. Bekleyen satırlar silinmez. Süreleri dolmadan aynı
moda dönülürse işçi onları yeniden alabilir.
Eski imaja dönerken teslim modu sütunu yerinde kalır. Bu sütunu ekleyen
[`20261220130000` göçünü geri almak](database-migrations.md#teslim-modu)
satırları korur, ancak hangi modda yazıldıkları bilgisi kaybolur.

`push` kanalını tanımayan bir sürüme dönmeden önce `push` bütün türlerden
çıkarılır. Tanınmayan kanalı atlayan bir imajda çıkarılmasa da ikinci
e-posta gitmez ([`inbox.md`](inbox.md#geri-dönüş)). `20261220120000` göçünü
geri almak `push`'u türlerden çıkarır ve teslim tablosunu düşürür.
