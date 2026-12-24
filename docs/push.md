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

## Kime gider

- **Yalnız `allowed_channels`'ında `push` olan kişiye, tür zorunlu olsa da.**
  Alan hiç gönderilmediyse push gitmez. E-posta ve kutunun kuralı aynı kalır
  ([`notifications.md`](notifications.md#kanal-seçimi-kişi-başına)).
- `push`'lu tür `inbox` da taşır
  (`400 notification_type.push_requires_inbox`; `PUT` ve `PATCH`): push, kutu
  öğesinin söylediğini söyler.

`channels.push`: `queued` en az bir telefonuna satır yazılan kişiler, `failed`
kutu metni render edilemediği için bir şey almayanlar, `skipped`:

| Neden | Ne zaman |
|---|---|
| `push_off` | `SKYNOTIFY_PUSH=off` |
| `not_allowed` | `allowed_channels`'ta `push` yok ya da alan gönderilmedi |
| `no_device` | Kayıtlı telefonu yok |
| `permission_denied` | Telefonlarının hiçbirinde bildirim izni yok |
| `unknown_person` | Keycloak'ta kişi yok |
| `disabled` | Hesabı kapalı ya da core hesabı siliyor |
| `directory_unavailable` | Yalnız push için sorulan kişide Keycloak yanıt vermedi |

Keycloak'a yalnız telefonu olan kişi için, e-postayla birlikte en çok bir kez
sorulur. Yalnız push için sorulan kişide 2 saniyede yanıt gelmezse o kişinin
push'u atlanır; e-posta, kutu ve öteki alıcılar sürer. Üç kişide yanıt gelmezse o
bildirimde başkası sorulmaz. Atlanan push aynı anahtarla yeniden denenmez.
E-postanın adresi için sorulan kişide yanıt gelmezse hiçbir şey saklanmaz
(`503 notification.directory_unavailable`).

## Teslim satırı

Bildirimin kendi işleminde yazılır; aynı `Idempotency-Key` ikinci satır yazmaz.

| Alan | Değer |
|---|---|
| `title` | Kutu öğesinin başlığı, olduğu gibi |
| `body` | Kutu öğesinin özeti (`summary`), en çok 240 karakter: uzunsa ilk 239'unun sonundaki boşluklar atılır, `…` eklenir |
| `data` | `type`, `inbox_id` ve varsa `link`; hepsi metin. `event.message`'ta `link` yok |
| `expires_at` | 3 gün ya da bildirimin `expires_at`'i, hangisi erkense |
| `status` | `pending`, sonra `sent`, `validated`, `failed` (`error_code`) ya da `expired` |

### Etkinlik mesajı (`event.message`)

Başlık etkinliğin adı ve düzenleyicinin konusudur
(“GECEKODU 2026: Atölye 15 dakika geç başlayacak”), gövde mesajın başıdır;
telefonun ayarına göre ikisi de kilit ekranında görünebilir. Mesajın tamamı
kutuda ve e-postada kalır.

Bildirime dokunulunca uygulama, oturumdaki kişinin token'ıyla
[`POST /v1/me/inbox/{inbox_id}/read`](inbox.md#kişinin-kendi-uçları) çağırır ve
mesajı yanıttaki `title` ile `summary`'den gösterir. Öğe silinmiş, süresi dolmuş
ya da başkasınınsa yanıt `404`'tür.

## Telefon el değiştirirse

Telefona başka bir hesap girince ya da kayıt silinince eski kişinin bekleyen
satırları da silinir. **Gönderen ayrıca teslimden hemen önce cihazın o anki
`user_id`'sini okumalıdır; satırın `user_id`'siyle aynı değilse göndermez,
satırı kapatır.**

## Saklama ve silme

Kutu süpürmesiyle birlikte (`sweepInbox`, açılışta ve saatte bir; günlüğe yalnız
sayılar, `"event":"push_sweep"`):

- süresi dolmuş bekleyen satır `expired` olur (o an gönderilmekte olan kalır);
- sonucu yazılmış satır 7 gün sonra silinir.

Hesap silme, kişinin satırlarını ve metni onu adıyla ya da adresiyle anan
satırları siler (`push_deliveries_deleted`). Kısaltılmış gövdede yarım kalan ad,
kutu öğesinin tam metninden bulunur.

**Yedekten dönüş:** eski döküm, çıkışta silinmiş ya da başka hesaba geçmiş bir
telefonu eski kişiye geri getirir. Dönüşten sonra, push açılmadan önce
`device_registrations` boşaltılır (teslim satırları da onunla gider); uygulamalar
bir sonraki açılışta yeniden kaydolur.

## Geri dönüş

Bayrağı `off` yapıp yeniden başlatmak yeni satır yazmayı keser. Önceki imaja
dönmeden önce `push` bütün türlerden çıkarılır; tanınmayan kanalı atlayan bir
imajda çıkarılmasa da ikinci e-posta gitmez
([`inbox.md`](inbox.md#geri-dönüş)). `down` göçü `push`'u türlerden ve onların
sürümlerinden çıkarır, tabloyu düşürür.
