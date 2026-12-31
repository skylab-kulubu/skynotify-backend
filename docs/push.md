# Anlık bildirim kanalı: `push`

Bir Bildirim türünün kanallarında `push` varsa `POST /v1/notifications`, kişinin
kayıtlı her telefonu ([`devices.md`](devices.md)) için bir teslim satırı yazar
(`push_deliveries`). İşçi satırları Firebase Cloud Messaging'in (FCM) HTTP v1
ucuna gönderir. **Varsayılan olarak kapalıdır.** Yanıttaki `queued` kuyruğa
alınan kişidir, telefonun gösterdiğini söylemez.

## Bayrak: `SKYNOTIFY_PUSH`

| Değer | Ne olur |
|---|---|
| `off` (varsayılan) | FCM ayarları okunmaz, teslim satırı yazılmaz, işçi başlamaz, istek başarısız olmaz; `push`'lu türün alıcıları `push_off` sayılır. E-posta ve kutu değişmez |
| `validate` | Satırlar yazılır, işçi FCM'e yalnız denetletir (`validate_only`); telefonda bir şey görünmez, satır `validated` olur |
| `on` | İşçi telefona gönderir; FCM kabul ederse satır `sent` olur |

Her satır yazıldığı andaki modu taşır (`delivery_mode`, sonradan değişmez) ve
işçi yalnız kendi modundaki satırı alır: `validate` ile yazılmış satır, bayrak
`on` olunca telefona gitmez. Modu olmayan satırı (önceki sürüm yazdı) kimse
almaz, süresi dolunca kapanır.

`MAIL_SENDER=paused` iken satırlar yazılmaya devam eder, işçi başlamaz.

## Ayarlar

`validate` ve `on` için aşağıdaki iki ayar ve `CORE_URL` gerekir.
Geçersiz mod, eksik veya bozuk ayar açılışı durdurur. Hata mesajında yalnız
ilgili değişkenin adı ve neden yer alır.

| Değişken | Beklenen değer |
|---|---|
| `SKYNOTIFY_FCM_PROJECT_ID` | Uygulamaların kullandığı Firebase projesinin metin kimliği |
| `SKYNOTIFY_FCM_SERVICE_ACCOUNT_JSON` | Aynı projede yalnız mesaj gönderme yetkili servis hesabının ham JSON'u veya standart Base64 karşılığı. Sır OpenBao'da, dağıtım ayarında yalnız başvurusu tutulur |

Başlangıçta doğrulama yereldir. `/ready` Firebase'i sorgulamaz. İşçi bir
teslim aldığında yetkilendirme için gereken erişim belirtecini alır ve
süresinin son dakikasında, bir sonraki denemeden önce yeniler.

iOS teslimi için APNs anahtarı doğrudan Firebase projesine yüklenir. Bu
anahtar SkyNotify'a verilmez.

`on` yapmadan önce:

- [core-backend#779](https://github.com/skylab-kulubu/core-backend/pull/779)
  yayında olmalı: tercih oradan sorulur. Yayında değilse core soruyu reddeder;
  bir dakikadan eski satırlar bekler ve son tarihlerinde gönderilmeden kapanır.
- Yukarıdaki ayarlar ve APNs anahtarı verilmiş, `validate` ile denenmiş olmalı.
  İşçi açılışta core'a boş bir tercih sorusu sorar: günlükte `push_core_ready`
  görünmeli, `push_core_channel_refused` görünmemeli.

## Kime gider

- **Yalnız `allowed_channels`'ında `push` olan kişiye, tür zorunlu olsa da.**
  Alan hiç gönderilmediyse push gitmez. E-posta ve kutunun kuralı aynı kalır
  ([`notifications.md`](notifications.md#kanal-seçimi-kişi-başına)).
- `push`'lu tür `inbox` da taşır
  (`400 notification_type.push_requires_inbox`; `PUT` ve `PATCH`): push, kutu
  öğesinin söylediğini söyler.

### Kutu metni telefonda

Push alan türün kutu metni kilit ekranında da görünür. Başlık, özet ve bağlantı
yalnız şu alanları okur; liste kodda sabittir (`lockScreenFields`,
`internal/handlers/lock_screen_text.go`), türün `sample_variables`'ına bakmaz:

`EventId`, `EventName`, `EventDate`, `EventStart`, `StartsAt`, `EndsAt`, `Venue`,
`NewStartsAt`, `NewEndsAt`, `NewVenue`, `ChangeSummary`, `ChangedFields`,
`CancelledBy`, `TeamName`, `OwnerTeam`, `Items` ve öğenin `Title`'ı;
`event.message`'da ayrıca `Message`. Üyelik, yetki, güvenlik ve sertifika türleri
yalnız kendi alanlarını da okur (`lockScreenTypeFields`: `GroupName`, `Action`,
`EventTitle`, `AwardName` gibi). Telefonun göstermeyip yalnız açtığı bağlantı
ayrıca grup ve görev kimliğini alabilir (`lockScreenLinkFields`).

**Sertifikalarda** kutu öğesinin bağlantısı doğrulama numarasını taşır; push'un
bağlantısı onun yerine kişinin Hesap Merkezi'ndeki bildirimleridir
(`https://my.yildizskylab.com/notifications`, giriş ister). Numara Google ve
Apple'dan geçmez, kutudaki ve postadaki bağlantı değişmez.

**Ekip görevlerinde** (`team.task.*`) özet görevin elle yazılan başlığını taşır.
Telefon onun yerine sabit bir cümle gösterir (`push.FixedBody`:
“Ekibinde bir görev güncellendi.”); özet kutuda ve e-postada olduğu gibi kalır ve bu kurala bağlı
değildir.

- Bilet kodu ve bağlantısı, neden, not, kişi adı ve kişiye özel bağlantı
  geçmez. Alan adı yazmadan bütün veriyi ya da bir öğeyi basan biçim de geçmez:
  `{{.}}`, `{{$}}`, `{{.Items}}`, `{{range .Items}}{{.}}{{end}}`,
  `{{index . "TicketCode"}}`.
- Türün sonraki hali `push` taşıyorsa her yazımda denetlenir: metin yazılırken,
  yalnız kanal değişirken (duran metin), sürüme dönerken ve seed'de. Uymazsa
  hiçbir şey yazılmaz: `notification_type.inbox_variant_invalid`; `PATCH` ve
  geri yüklemede `422`, `params.errors`'ta `not_allowed` ve `name`; seed'de
  `400`, `params.part` ve `params.name`.
- `push`'u kapatmak her zaman mümkündür. `push`'suz türün metni ve e-posta
  bu kurala bağlı değildir.
- Gönderimde de aynı denetim yapılır: kuraldan önce yazılmış bir metin uymuyorsa
  push yazılmaz (`text_not_allowed`), kutu ve e-posta gider.

`channels.push`: `queued` en az bir telefonuna satır yazılan kişiler, `failed`
kutu metni render edilemediği için bir şey almayanlar, `skipped`:

| Neden | Ne zaman |
|---|---|
| `push_off` | `SKYNOTIFY_PUSH=off` |
| `not_allowed` | `allowed_channels`'ta `push` yok ya da alan gönderilmedi |
| `no_device` | Kayıtlı telefonu yok |
| `permission_denied` | Telefonlarının hiçbirinde bildirim izni yok |
| `type_unsupported` | Uygulamada bu türün [bildirim kanalı](#telefonun-bildirim-kanalları) yok |
| `text_not_allowed` | Türün kutu metni telefonda görünmemesi gereken bir şey okuyor ([kural](#kutu-metni-telefonda)) |
| `unknown_person` | Keycloak'ta kişi yok |
| `disabled` | Hesabı kapalı ya da core hesabı siliyor |
| `directory_unavailable` | Yalnız push için sorulan kişide Keycloak yanıt vermedi |

Keycloak'a yalnız telefonu olan kişi için, e-postayla birlikte en çok bir kez
sorulur. Yalnız push için sorulan kişide 2 saniyede yanıt gelmezse o kişinin
push'u atlanır; e-posta, kutu ve öteki alıcılar sürer. Üç kişide yanıt gelmezse o
bildirimde başkası sorulmaz. Atlanan push aynı anahtarla yeniden denenmez.
E-postanın adresi için sorulan kişide yanıt gelmezse hiçbir şey saklanmaz
(`503 notification.directory_unavailable`).

### Telefonun bildirim kanalları

| Kanal (`channel_id`) | Türler | core'daki tercih |
|---|---|---|
| `event_updates` | bilet, etkinlik değişikliği, görevlilik; sertifika (`core.certificate`, `core.award-certificate`, `core.certificate-revoked`), yarışma kaydı (`competition.entry-added`, `competition.entry-removed`) | `event:updates` |
| `event_reminders` | hatırlatma, geri bildirim formu | `event:reminders` |
| `event_messages` | düzenleyici mesajı | `event:messages` |
| `account_membership` | `club.team-membership`, `club.role-membership`, `club.group-membership`, `club.app-role`, `club.management-term` | `account:membership` |
| `account_security` | `account.security-alert` | `account:security` |
| `team_tasks` | `team.task.*` | `team:<groupId>:calisma`; ekip, kutu öğesinin `/my-teams/{id}/tasks/{id}` bağlantısından okunur |

core, son üç kanalın türlerine ve sertifika ile yarışma kaydına `push` iznini
yalnız `COMMUNICATION_PREFERENCE_PHONE=on` iken yazar. Kapalıyken ya da core
eskiyken bu türler telefona gitmez, posta ve kutu değişmez.

## Teslim satırı

Bildirimin kendi işleminde yazılır; aynı `Idempotency-Key` ikinci satır yazmaz.

| Alan | Değer |
|---|---|
| `delivery_mode` | Yazıldığı andaki `validate` ya da `on` |
| `title` | Kutu öğesinin başlığı, baştaki ve sondaki boşluklar olmadan |
| `body` | Kutu öğesinin özeti (`summary`), baştaki ve sondaki boşluklar olmadan, en çok 240 karakter: uzunsa ilk 239'unun sonundaki boşluklar atılır, `…` eklenir |
| `data` | `type`, `inbox_id` ve varsa `link`; hepsi metin. `event.message`'ta `link` yok |
| `expires_at` | 3 gün ya da bildirimin `expires_at`'i, hangisi erkense |
| `status` | `pending`, sonra `sent`, `validated`, `failed` (`error_code`) ya da `expired` (`error_code` son bekleme nedenidir) |

### Etkinlik mesajı (`event.message`)

Başlık etkinliğin adı ve düzenleyicinin konusudur
(“GECEKODU 2026: Atölye 15 dakika geç başlayacak”), gövde mesajın başıdır;
telefonun ayarına göre ikisi de kilit ekranında görünebilir. Mesajın tamamı
kutuda ve e-postada kalır.

İstek (hedef, JSON kaçışları ve iOS'taki ikinci metin dahil) FCM'in 4096 bayt
sınırını aşarsa yalnız gövde kısalır: karakter bölünmeden sığan en uzun başlangıç
ve `…`; hiçbiri sığmazsa yalnız başlık gider. Gövdesiz de sığmayan, ya da başka
türden olup sığmayan teslim `payload_too_large` ile kapanır. Kuyruk satırı ve
kutu metni değişmez.

Bildirime dokunulunca uygulama, oturumdaki kişinin token'ıyla
[`POST /v1/me/inbox/{inbox_id}/read`](inbox.md#kişinin-kendi-uçları) çağırır ve
mesajı yanıttaki `title` ile `summary`'den gösterir. Öğe silinmiş, süresi dolmuş
ya da başkasınınsa yanıt `404`'tür.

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
| HTTP 400 | `failed`, hata kodu `fcm_rejected`. Cihaz kaydı korunur |
| HTTP 403 ve `SENDER_ID_MISMATCH` | Adres başka bir Firebase projesinin. `failed`, hata kodu `sender_id_mismatch`. Sayaç ve uyarı |
| Diğer 403 | Kalan süre elverirse en erken 5 dakika sonra yeniden denenir, hata kodu `fcm_forbidden`. **Bütün kuyruk 5 dakika bekler.** Sayaç ve uyarı |
| Düz 401 (Apple hatası olmayan) | Belirteç yenilenir, kalan süre elverirse yeniden denenir (`fcm_retry`). Yeni belirteç de reddedilirse yetkilendirme hazırlanamamış sayılır |
| HTTP 429, bütün 5xx yanıtları veya bağlantı hatası | Kalan süre elverirse yeniden denenir, hata kodu `fcm_retry` |
| Erişim belirteci alınamadı veya yetkilendirme hazırlanamadı | FCM'e istek gitmez. Kalan süre elverirse yeniden denenir, hata kodu `fcm_auth_unavailable`. **Bütün kuyruk 1 dakika bekler.** Ayrı sayaç ve uyarı |
| Diğer yanıtlar, düz 404 dahil | `failed`, hata kodu `fcm_unknown`. Cihaz kaydı korunur |

İlk bekleme 30 saniyedir, her denemede iki katına çıkar ve 10 dakikada
durur. Daha uzun bir `Retry-After` değeri önceliklidir. 429 için alt sınır
60 saniyedir. 429'da ve `Retry-After`'lı 5xx'te bütün kuyruk da o kadar, en çok
10 dakika bekler. İşçi bu süreye en çok dörtte biri kadar rastgele süre ekler.
Sonraki deneme son tarihe yetişmeyecekse satır `expired` olur.

FCM'e tek HTTP/2 bağlantısı açık tutulur; ağın sessizce kopardığı bağlantı
`ping` ile en çok 15 saniyede fark edilip kapatılır. Bir istek en çok 15 saniye
sürer.

Yanıt kaybolursa FCM önceki isteği almış olabilir. Yeniden denemelerde aynı
bildirim kimliği Android'de `tag`, iOS'ta `apns-collapse-id` olarak kullanılır.
Bu, tekrar görünme olasılığını azaltır. Tek gösterim garantisi yoktur.
Android'de `collapse_key` gönderilmez. iOS rozeti görülmemiş kutu öğelerini
sayar. `thread-id` etkinlik mesajı için `event_messages`, diğer türler için
etkinlik kimliğidir. Bağlantı `/events/{uuid}` değilse ve bildirimin kaynağı
bir etkinlik değilse türün kanal adı (`event_updates`, `event_reminders`)
kullanılır. Bozuk ya da birbiriyle çelişen etkinlik kimliği `invalid_input`
ile kapanır. `apns-collapse-id` her durumda bildirimin kendi kimliğidir.

## Göndermeden önce

Satır yazıldıktan sonra değişenler, istek hazır olduktan sonra yeniden okunur:

| Ne | Yanıt gelmezse | Artık olmuyorsa |
|---|---|---|
| Hesap Keycloak'ta var ve açık mı | Gönderilmez, yeniden denenir (`directory_unavailable`) | `failed`, `refused` |
| Kişi bu tür için push'u kapattı mı (core) | Gönderilmez, yeniden denenir (`preference_unavailable`) | `failed`, `opted_out` |
| Telefonun sahibi, izni ve adresi, hesap engeli, kutu öğesi, süre, kira | Gönderilmez | `failed` ya da `expired`, neden `error_code`'da |

**Tercih** core'a `POST /v1/audiences/recipients/resolve` ile, `channel: "push"`
ve türün tercih kategorisiyle (`event:updates`, `event:reminders`,
`event:messages` ve [ötekiler](#telefonun-bildirim-kanalları)) sorulur. Bir
dakikadan yeni satırda bildirimin kendi
`allowed_channels`'ı geçerlidir, sorulmaz; core'un yanıtı da bir dakika
kullanılır. Bir soru, o türden bekleyen en çok 1000 kişiyi birlikte sorar.
core'un henüz tanımadığı yeni hesabın satırı da yanıt gelmemiş gibi bekler.
core `push` kanalını tanımıyorsa (`400`) satır aynı biçimde bekler, hata kodu
`core_channel_refused`. Yalnız core'un telefon tercihleri açıkken bildiği bir
kategoriye (`account:…`, `team:…`) core `400` ve `recipients_resolve_invalid`
derse satır beklemez, `failed` ve `core_category_refused` ile kapanır; bu yanıt da
bir dakika kullanılır. Başka bir `400`'de satır bekler. Etkinlik satırları
etkilenmez. core'da tercih anahtarı (`COMMUNICATION_PREFERENCE_KEY`) yoksa uç
`503` verir ve push bekler.

Telefona başka bir hesap girince ya da kayıt silinince eski kişinin bekleyen
satırları da silinir. Son okumayla ağ isteği arasında kısa bir aralık kalır:
uygulama çıkışta kaydı silmeli, bildirimi açarken öğeyi oturumdaki kişinin
token'ıyla okumalıdır.

FCM bir adresin öldüğünü söyleyince (`404` ve `UNREGISTERED`) kayıt yalnız
sahibi, adresi ve son kayıt zamanı gönderilenle aynıysa ve deneme hâlâ
geçerliyse silinir; teslim satırları da onunla gider.

## İzleme

Kabın içinden erişilen `GET /v1/metrics`, `validate` ve `on` modlarında
şu ölçümleri sunar. `off` modunda bu seriler yayımlanmaz.

| Ölçüm | Nasıl okunur |
|---|---|
| `skynotify_push_pending` | Geçerli modda süresi dolmamış bekleyen satırlar. Kiradakiler ve tekrar sırasındakiler dahil |
| `skynotify_push_oldest_pending_age_seconds` | Aynı kümedeki en eski satırın saniye cinsinden yaşı. Kuyruk boşsa sıfır |
| `skynotify_push_deliveries_total{result="…"}` | İşçinin kaydettiği sonuçlar. `sent`, `validated`, `retry`, `failed`, `expired`, `unregistered`, `refused` (hesap, izin ya da tercih), `core_category_refused` (core'da tercihi olmadığı için gönderilmeden kapanan üyelik, güvenlik ve görev push'ları; artıyorsa `COMMUNICATION_PREFERENCE_PHONE` kapanmıştır) |
| `skynotify_push_apple_auth_errors_total` | Apple kimlik hataları. Bunlar ayrıca `failed` içinde sayılır |
| `skynotify_push_fcm_auth_unavailable_total` | Yetkilendirme hazırlanamadığı için FCM'e gidemeyen denemeler. Bunlar ayrıca `retry` ya da `expired` içinde sayılır |
| `skynotify_push_fcm_forbidden_total` | FCM'in 403 yanıtları: servis hesabının izni ya da projesi yanlış |
| `skynotify_push_preference_unavailable_total` | core tercih sorusuna yanıt vermediği için bekletilen denemeler. Bunlar ayrıca `retry` ya da `expired` içinde sayılır |
| `skynotify_push_core_channel_refused_total` | core `push` kanalını tanımadığı için reddedilen sorular. Artıyorsa core'un sürümü eskidir |

Kuyruk sorgusu başarısızsa o okumada iki kuyruk ölçümü de yayımlanmaz.
Sayaçlar süreç başınadır. Süpürücünün kapattığı satırlar işçi sayaçlarına
girmez. Kişi, cihaz adresi ve mesaj içeriği ölçümlere veya günlüklere eklenmez.

İşçi, iOS için doğrulanmış `401 THIRD_PARTY_AUTH_ERROR` sonucunu `failed`
olarak kaydettiğinde Apple hata sayacını her defasında artırır. İlkinde hemen
`event=push_apple_auth_error` içeren sabit bir `WARN` kaydı yazar. Aynı işçi
bir sonraki uyarıyı en erken beş dakika sonra yeni bir hata kaydedildiğinde
yazar. Kira kaybında, veritabanı hatasında, düz 401 yanıtında veya Android
tesliminde bu uyarı verilmez.

Erişim belirteci alınamadığında veya yetkilendirme hazırlanamadığında işçi
sonucu kaydedince `skynotify_push_fcm_auth_unavailable_total` sayacını artırır
ve `event=push_fcm_auth_unavailable` içeren sabit bir `WARN` kaydı yazar. Bu
uyarı da işçi başına en çok beş dakikada bir yazılır. Kayıtta servis hesabı,
belirteç veya Google'ın yanıtı yer almaz. Servis hesabını, anahtarın
geçerliliğini ve `oauth2.googleapis.com` erişimini kontrol edin.

Aynı biçimde, sabit metinle ve en çok beş dakikada bir: `push_fcm_forbidden`
(403), `push_core_channel_refused` (core `push` kanalını tanımıyor) ve
`push_core_category_refused` (core'da bu tercih yok). İşçi
açılışta core'a boş bir tercih sorusu sorar ve yanıt alana kadar dakikada bir
yineler: yanıt gelirse `push_core_ready`, core'a ulaşılamazsa
`push_core_unavailable` yazar.

## Kapanış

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
satırları siler (`push_deliveries_deleted`). Kısaltılmış gövdede yarım kalan ad,
kutu öğesinin tam metninden bulunur.

**Yedekten dönüş:** `MAIL_SENDER=paused` ve `SKYNOTIFY_PUSH=off` ile
dönülür. Eski döküm, çıkışta silinmiş ya da başka hesaba geçmiş bir telefonu
eski kişiye geri getirir. Dönüşten sonra, push açılmadan önce
`device_registrations` boşaltılır (teslim satırları da onunla gider); uygulamalar
bir sonraki açılışta yeniden kaydolur.

## Geri dönüş

Bayrağı `off` yapıp yeniden başlatmak yeni satır yazmayı ve göndermeyi keser;
bekleyenler, süreleri dolmadan aynı moda dönülürse gönderilir. Önceki imaja
dönmeden önce `push` bütün türlerden çıkarılır; tanınmayan kanalı atlayan bir
imajda çıkarılmasa da ikinci e-posta gitmez
([`inbox.md`](inbox.md#geri-dönüş)). `delivery_mode`'u geri alan göç satırları
korur, modlarını siler ([`database-migrations.md`](database-migrations.md#teslim-modu));
bir önceki `down` göçü `push`'u türlerden ve onların sürümlerinden çıkarır,
tabloyu düşürür.
