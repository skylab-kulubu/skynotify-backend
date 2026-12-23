# API sözleşmesi, kimlik ve yetki

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Hata gövdesi (RFC 9457)

Her hata `application/problem+json` döner ([ADR 0010](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0010-rfc7807-not-dataresult.md); RFC 9457, RFC 7807'nin
yerine; core-backend'in biçimi): `type` (`about:blank`), `title` (durumun
HTTP adı: `Conflict`, `Not Found`), `status`, `detail` (insan için ileti),
`instance` (isteğin yolu, sorgu dizesi olmadan). SkyNotify'ın önceki gövdesi
uzantı üyesi olarak aynen durur (RFC 9457 §3.2): `code` (makinenin okuduğu
hata kodu, örn. `mail_approval.state_conflict`), `message` (`detail` ile
aynı), varsa `params`. İstemciler `code` ve `params` okumaya devam eder.
`code` ve `message` başta yazılır: gövdenin yalnız başını basan bir
istemci (Template seed günlüğü) onları yine görür. Core'un tanı okuması
gövdeyi 2 KiB'ta keser ve kesik JSON'u ayrıştıramaz; tam gövdede `message`
okur, o da yerinde durur. Dikkat: `status` artık hata gövdesinde HTTP durumu (sayı); başarılı
yanıtında `status` adında başka bir alan taşıyan bir uç (ör. gönderim
denetimi) için hata ve başarı gövdesini aynı tipe açan istemci kırılır.

```json
{"code":"mail_approval.state_conflict","message":"…","type":"about:blank","title":"Conflict","status":409,
 "detail":"…","instance":"/v1/mail_approvals/…/approve","params":{"state":"approved"}}
```

Fiber'in geri çevirdiği istek nedenini kodla söyler: `request.malformed`
(400: HTTP olarak okunamayan istek), `request.too_large` (413),
`request.headers_too_large` (431).

Belgelenen biçimde olmayan gövde (JSON değil, alanın türü yanlış) 400
`validation.error`'dır; `params.errors[].field` alanı, bilinmiyorsa `body`'yi
söyler. Cihaz ucu `device.invalid`, engellenen adresi açma ucu
`suppression.reason_required` der.

Yolda UUID olmayan kimlik 400 `request.id_invalid`'dir; `params.field` hangi
kimlik olduğunu söyler (`id`, `recipientId`, `itemId`). Yeni uç bunun için
`handlers.pathID` kullanır. Şu uçlar kendi yanıtını korur: gönderimin takip,
olay, içerik görüntüleme ve kuyruk satırı uçları `request.malformed`;
engellenen adresler `suppression.id_invalid`; cihazlar `device.invalid`; onay
istekleri, gelen kutusu, Forms kaynağı ve şablonun taslak, sürüm, zorunlu
değişken ve değişken etiketi uçları 404 `server.not_found`.

Benzersizlik çakışması (409) yalnız çağıranın düzeltebileceği kısıtta özgül kod
alır (`template.key_taken`); ötekiler `server.conflict` kalır. Yanıtta kısıt
adı, SQL metni ya da çakışan değer yoktur; eşleme
`internal/handlers/unique_conflict.go`'dadır.

Hesap silme (`/v1/account-erasures`) ve takip geri alma uçları
zaten problem+json dönüyordu; biçimleri değişmedi.

## API belgesi (`/docs/openapi.json`, [ADR 0102](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0102-the-api-reference-lives-at-the-api-root-and-each-service-serves-its-own-openapi-document.md))

`GET /docs/openapi.json` (dışarıdan `/api/skynotify/docs/openapi.json`) bütün
uçları anlatan OpenAPI 3.1 belgesidir; `api.yildizskylab.com` kökündeki API
belge sayfası onu çalışma anında okur. Belge `make docs` ile üretilir ve
depoya işlenir: swag `/v1` uçlarının açıklamalarından `docs/swagger.json`'ı
yazar, `internal/apidoc` onu `/v1` dışındaki uçların elle yazılmış
belgeleriyle (`docs/*-public.openapi.yaml`: durum, takip, abonelikten çıkış)
birleştirip `docs/openapi.json`'a yazar. Sunucu adresleri görelidir
(`/api/skynotify/v1`, `/v1` dışındakiler `/api/skynotify`); OAuth adreslerine
başlangıçta `KEYCLOAK_REALM_URL` konur.

Her işlemde `@ID` (operationId, camelCase, değiştirmek kırılan değişikliktir)
ve `@Security` vardır: kişi uçları `keycloak`, core'un çağırdığı servis uçları
`keycloakApp[<rol>]` ve "Uygulama izni (yalnız servis hesabı)" işareti
(`@x-badges`). Etiketler Türkçedir ve `main.go`'daki `@tag.name` bloklarında
açıklamasıyla tanımlıdır. Hata gövdeleri `apperrors.Problem`'dır; belgede
`Problem` şeması ve `application/problem+json` olarak görünür
(`internal/apidoc`). CI (`checks.yml` `static` işi) belgeyi yeniden üretip farkı
kırmızı sayar, e-skylab'ın OpenAPI kapısıyla sözleşmeyi denetler ve hedef
dala göre kırılan değişikliği uyarı olarak yazar. `TestEveryRouteIsDocumented`
her kayıtlı rotanın belgede olduğunu denetler; `/docs/openapi.json`'ın
kendisi de "Durum" altında belgededir, gizli rota yoktur. Servis yalnız
`internal/apidoc/realm`'i içe alır; YAML okuyan birleştirici ikiliye girmez.

## Ters proxy ve istemci IP'si

SkyNotify bir ters proxy'nin arkasında çalışır. Proxy, çağıranın gönderdiği
`X-Forwarded-For` başlığını atar ve kendi başlığını yazar; bu yüzden başlık
yalnızca bağlantı o proxy'lerden birinden geldiğinde okunur. Diğer tüm
çağıranlar için `ctx.IP()` soket adresini döndürür.

- `TRUSTED_PROXY_RANGES` — virgülle ayrılmış CIDR aralıkları; tek bir adres o
  tek makine anlamına gelir. Varsayılan:
  `10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.0/8,::1/128,fc00::/7`.

IP adresi kişisel veridir: loglar istemcinin adresini ve User-Agent'ını
yazmaz. Gerekirse yalnız sınıfını yazar (`"client"`: `loopback`, `private` —
Docker ağları, RFC 1918, `fc00::/7` —, `link_local`, `public`, `unknown`);
bugün bunu yazan tek satır veritabanında bulunamayan kaydın 404'üdür.

Liste servis trafiğe açılmadan önce doğrulanır: CIDR aralığı ya da adres
olmayan bir girdi atlanmak yerine başlatmayı durdurur. Proxy bir konteyner
olduğu ve ağ içindeki adresi her yeniden oluşturulduğunda değiştiği için tek
bir adres yazılmaz, paylaşılan ağın aralığı yazılır.

## Keycloak

SkyNotify'ın izinleri `KEYCLOAK_CLIENT_ID` istemcisinin (varsayılan `skynotify`)
rolleridir: `skynotify:access` giriş kapısı, `templates:*`, `lists:*`,
`mails:*` kaynak rolleri, `skynotify:mails:approve` mail onayı. Mail onayına
sunmak, sunulanı okumayı ister: `skynotify:templates:read`, listeye sunmak için
ayrıca `skynotify:lists:read`. Eksik olana 403 döner ve `params.missing_roles`
eksik rolleri sayar.

Bir şablonu **sistem şablonu** yapmak ya da bu işareti kaldırmak (`PUT
/v1/templates/by-key/{key}` gövdesindeki `system`) ayrı bir rol ister:
`skynotify:templates:system`. Onu yalnız Template seed'in servis hesabı
(`skynotify-seed`) taşır, hiçbir kişi ya da grup taşımaz; çünkü `account.*` ya
da `keycloak.*` sistem şablonu bastırma listesini atlar ve hesap şeridinden
gider. Rolü olmayan (`skynotify:templates:write` sahibi operatör) aynı uçla
sistem şablonunun içeriğini yine yeniden yazabilir, ama `system` şablonda ne
ise onu göndermelidir (yeni anahtar için `false`); başkasını gönderirse
`403 server.forbidden` döner (`params.missing_roles:
["skynotify:templates:system"]`, `params.field: "system"`, `params.system`
şablonun bugünkü işareti) ve hiçbir şey yazılmaz.

`KEYCLOAK_SERVICE_CLIENT_ID` (`skynotify-backend`) istemcisinin service
account'u Keycloak'tan okur: gönderim ve listeler için grupları ve üyelerini,
mail onayında da `skynotify:mails:approve` rolünü kimin taşıdığını (doğrudan ya
da bir grup üzerinden). Bunun için `realm-management` istemcisinin şu rolleri
gerekir:

- `view-users` — kullanıcıları, grupları ve üyelerini okumak;
- `view-clients` — istemciyi clientId ile bulup rolünün kullanıcılarını ve
  gruplarını okumak.

`view-clients` yoksa mail onayı yine çalışır, ama onaycılar bulunamaz ve
sunuşun yanıtı `notification.problem: approver_lookup_failed` der.

Bu Admin REST çağrıları (`/admin/realms/<realm>/…`) ve service account'un
onlar için aldığı token, `KEYCLOAK_ADMIN_URL` verilmişse oraya gider (ör.
Docker ağının içinden `http://<keycloak servisi>:8080`); verilmemişse
bugünkü gibi `KEYCLOAK_REALM_URL`'in köküne. Değer `KEYCLOAK_REALM_URL`'in
kökü gibi bir taban adrestir: sondaki `/` ve `/realms/<realm>` atılır;
mutlak `http`/`https` olmayan, kimlik bilgisi, sorgu ya da `/admin`,
`/realms` taşıyan değer açılışı durdurur (hata değeri değil değişkeni
söyler). Açılışta `keycloak admin REST: KEYCLOAK_ADMIN_URL` satırı yazılır.
Token denetimleri değişmez: `/v1` token'larının issuer'ı ve JWKS'i, silme ucunun issuer'ı ve JWKS'i,
erişim kapısının issuer eşitliği `KEYCLOAK_REALM_URL`'de kalır. Keycloak
token'ı hangi adresten verirse versin `iss`'e public adını (`KC_HOSTNAME`)
yazar. Amaç, Keycloak'ın public adında `/admin`'i kenarda kapatabilmek
(Keycloak'ın reverse proxy kılavuzu `/admin/`'i dışarı açmaz).

Mail onayı bildirimlerindeki linkler `SKYNOTIFY_UI_URL` altına kurulur
(varsayılan `https://notify.yildizskylab.com`, iletişim konsolunun adresi;
[ADR 0090](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0090-product-hostnames-are-english-proper-names-stay-old-names-are-deleted.md)). Eski `iletisim.` ve `mail.` adları yönlendirme olarak tutulmaz;
geçişle birlikte silinir, daha önce gönderilmiş postalardaki konsol
linkleri çalışmaz.

## `/v1` token audience'ı (`V1_TOKEN_AUDIENCE_MODE`)

`/v1` token'ı yerelde doğrulanır (`internal/oidc`: realm'in JWKS'iyle imza, `iss`,
`exp`, `typ`). Bu, token'ın realm'in olduğunu kanıtlar ama kimin için verildiğini söylemez. Bu değişken `aud`'unda
`KEYCLOAK_CLIENT_ID` (varsayılan `skynotify`) olmayan token'a ne yapılacağını
seçer (RFC 9068 §4):

- `off` (varsayılan, yoksa da): `aud` okunmaz, davranış öncekiyle aynı.
- `log`: istek kabul edilir. token doğrulamasından ve rol denetiminden geçen her
  istek için bir uyarı satırı yazılır:
  `"event":"v1_token_audience_missing","azp":"<istemci>","mode":"log"`.
  Satırda yalnız çağıran istemcinin `azp`'si ve mod vardır. Token, `sub`, ad,
  e-posta ve IP yazılmaz. `azp`'siz ya da JWT olmayan token `"azp":"none"`
  olarak yazılır.
- `enforce`: aynı token'a `401` döner,
  `WWW-Authenticate: Bearer error="invalid_token"` ile. Satır `"mode":"enforce"`
  ile yazılır. Rol denetiminden önce çalışır: `aud`'u ve rolü olmayan token
  `403` değil `401` alır.

Başka bir değer açılışı durdurur. Açılışta `v1 token audience check` satırı
modu yazar. `aud`, token doğrulandıktan sonra token'dan okunur: imza, issuer ve süre
önce denetlenmiştir. Servis uçları (hesap silme, takip
geri alma) bundan etkilenmez, kendi yerel JWKS denetimleriyle `aud`'u zaten
şart koşar.

Bir haftalık sayım (production sunucusunda, salt okunur). Bu belgedeki komutlarda
`SERVIS`, production SkyNotify uygulamasının Swarm servis adıdır
(`docker service ls` gösterir):

```bash
docker service logs --raw --since 168h "$SERVIS" 2>&1 | grep -F '"event":"v1_token_audience_missing"' | grep -o '"azp":"[^"]*","mode":"[^"]*"' | sort | uniq -c | sort -rn
```
