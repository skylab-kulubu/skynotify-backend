<div align="center">
  <a href="https://github.com/skylab-kulubu/skynotify-backend">
    <img src="https://raw.githubusercontent.com/skylab-kulubu/skylab-assets/main/logos/skylab/skylab-colored.svg" alt="SKY LAB" height="90">
  </a>
  <h1>SKY LAB Notify</h1>
  <p>
    Kulübün bildirim ve posta servisi: şablon, liste, onay, gönderim ve takip API'si<br/>
    <code>skynotify-backend</code>
  </p>
  <p>
    <img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27">
    <img src="https://img.shields.io/badge/Fiber-v3-00ACD7" alt="Fiber v3">
    <img src="https://img.shields.io/badge/PostgreSQL-17-4169E1?logo=postgresql&logoColor=white" alt="PostgreSQL 17">
    <img src="https://img.shields.io/badge/OpenAPI-3.1-6BA539?logo=openapiinitiative&logoColor=white" alt="OpenAPI 3.1">
    <img src="https://img.shields.io/badge/ghcr.io-skynotify--backend-2496ED?logo=docker&logoColor=white" alt="GHCR imajı">
    <a href="https://github.com/skylab-kulubu/skynotify-backend/actions/workflows/checks.yml"><img src="https://github.com/skylab-kulubu/skynotify-backend/actions/workflows/checks.yml/badge.svg?branch=main" alt="Checks"></a>
    <img src="https://img.shields.io/badge/lisans-MIT-blue.svg" alt="MIT">
  </p>
</div>

Kullanıcıya görünen ad **Notify**'dır ("SKY LAB Notify"); teknik adlar
(depo, imaj, Keycloak istemcisi, roller, ortam değişkenleri) `skynotify` olarak
kalır. 24 Kasım 2026'ya kadar adı SkyMail'di ([ADR 0091](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0091-skymail-is-renamed-skynotify-and-the-name-skymail-goes-to-the-club-mailbox.md));
bugünkü SkyMail, kulüp adreslerinin posta kutusu ürünüdür (`skymail-backend`) ve bu
servisle ilgisi yoktur.

## Hızlı başlangıç

Hazır imaj GHCR'de herkese açıktır, giriş gerekmez:

```bash
docker pull ghcr.io/skylab-kulubu/skynotify-backend:latest
```

İmajlar linux/amd64 ve linux/arm64 içindir (tek OCI dizini; Apple Silicon'da emülasyonsuz),
SBOM ve kaynak kanıtı (provenance) imajın yanındadır. İstisna: ilk sürüm `v1.3.0` bu düzenden
önce derlendi; yalnız linux/amd64'tür ve SBOM'u yoktur. Bir sonraki sürümden itibaren hepsi
iki platformludur.
Sürümler SemVer'dir; her yayın bir `vX.Y.Z` GitHub Release'idir ve değişiklik notu oradadır.

| Etiket | Ne |
|---|---|
| `vX.Y.Z` | bir yayın; değişmez (main'de bir kez derlenen imaja eklenir, yeniden derlenmez) |
| `vX.Y`, `vX`, `latest` | o dizideki son yayın / son kararlı yayın |
| `sha-<7 haneli commit>` | tek bir commit'in imajı |
| `sandbox` | `main`'in son hali (her main push'unda); dış kurulum için değil |
| `production` | platformun production'ında koşan; dış kurulum için değil |

En kısa yol, PostgreSQL 17 ile birlikte gelen örnek compose dosyasıdır
([`examples/docker-compose.yml`](examples/docker-compose.yml)):

```bash
curl -fsSLO https://raw.githubusercontent.com/skylab-kulubu/skynotify-backend/main/examples/docker-compose.yml
cat > notify.env <<'EOF'
POSTGRES_PASSWORD=yerel-bir-parola
SMTP_PASS=kullanilmiyor
KEYCLOAK_REALM_URL=https://sso.example.com/realms/e-skylab
KEYCLOAK_SERVICE_CLIENT_SECRET=keycloakta-uretilen-sir
EOF
docker compose -f docker-compose.yml --env-file notify.env up -d
curl -i http://localhost:3000/ready
```

Örnek `MAIL_SENDER=paused` ile açılır: posta kuyruğa yazılır, gönderilmez.
Gerçek gönderim için STARTTLS'li bir SMTP rölesinin değerlerini verip
`MAIL_SENDER=on` yapın.

**Zorunlu ortam değişkenleri** (eksikse açılış durur; değerler örnektir):

| Değişken | Anlamı | Örnek |
|---|---|---|
| `DATABASE_URL` | PostgreSQL bağlantısı; havuz sınırı taşımalı | `postgres://skynotify:parola@postgres:5432/skynotify?sslmode=disable&pool_max_conns=5` |
| `SMTP_HOST`, `SMTP_PORT` | SMTP rölesi (STARTTLS zorunlu) | `smtp.office365.com`, `587` |
| `SMTP_FROM` | `off` şeridinin gönderen adresi | `noreply@example.com` |
| `SMTP_USER`, `SMTP_PASS` | SMTP AUTH kullanıcısı ve parolası (sır) | `noreply@example.com`, `…` |
| `SMTP_FQDN` | `Message-ID`'nin alan adı (`<kuyruk id@SMTP_FQDN>`) | `notify.example.com` |
| `KEYCLOAK_REALM_URL` | token'ların doğrulandığı realm | `https://sso.example.com/realms/e-skylab` |
| `KEYCLOAK_SERVICE_CLIENT_ID` | Notify'ın kendi istemcisi (servis hesabı) | `skynotify-backend` |
| `KEYCLOAK_SERVICE_CLIENT_SECRET` | o istemcinin sırrı (sır) | `…` |

**Sık kullanılan isteğe bağlı değişkenler:**

| Değişken | Varsayılan | Anlamı |
|---|---|---|
| `DATABASE_MIGRATIONS_MODE` | `off` | `apply`: bekleyen göçleri açılışta uygular. Boş veritabanında `apply` gerekir ([`docs/database-migrations.md`](docs/database-migrations.md)) |
| `DATABASE_MIGRATIONS_URL` | `DATABASE_URL` | yalnız göç işi (`skynotify-backend migrate`) okur: şemanın sahibi rolün adresi; uygulamanın ortamına girmez ([Göç işi](docs/database-migrations.md#göç-işi-skynotify-backend-migrate)) |
| `APP_PORT` | `3000` | dinlenen port |
| `MAIL_SENDER` | `on` | `paused`: kuyruğa yazar, göndermez |
| `KEYCLOAK_CLIENT_ID` | `skynotify` | rolleri Notify'ın izinleri olan istemci |
| `KEYCLOAK_ADMIN_URL` | yok | Admin REST çağrılarının gideceği iç adres |
| `TRUSTED_PROXY_RANGES` | özel ağlar | `X-Forwarded-For`'u okunan proxy aralıkları |
| `ACCOUNT_ACCESS_GATE_MODE` | `off` | hesap erişim kapısı: `off`, `log`, `enforce` ([`docs/account-access-gate.md`](docs/account-access-gate.md)) |
| `ACCOUNT_ACCESS_GATE_SOURCE` | `redis` | kapının okuduğu kaynak: core'un Redis'i, `compare` (Redis karar verir, kendi kayıt karşılaştırılır), `postgres` (kendi kayıt) |
| `EVENTS_ENABLED` | `false` | `true`: core'un olaylarının tüketicisi (`skynotify.core`, [Olaylar](#olaylar)); `RABBITMQ_*` ister |
| `EVENTS_ERASURE_ENABLED` | `false` | Core'un silme isteğini işler. `EVENTS_ENABLED=true`, `CORE_URL`, servis hesabına `account-erasures:read` izni ve havuzda en az iki bağlantı gerekir. |
| `ACCOUNT_ERASURE_EVENT_TIMEOUT` | `5m` | Olayla gelen bir silmenin ve `erasure-replay`'in bir satırının süre sınırı (1 sn–9 dk: bir teslim üç kez denenir, RabbitMQ onaysız teslimi 30 dakikada geri alır). Silme tek işlemdir ve saklanan bütün posta gövdelerini okur; sınır bir geçişin süresinden kısa olursa iş her seferinde baştan başlar ve hata kuyruğuna düşer. |
| `EVENTS_PUBLISH_ENABLED` | `false` | Makbuz yanıtlarını yayımlar. `EVENTS_ERASURE_ENABLED=true` gerekir. Kapalıyken yanıtlar PostgreSQL'de bekler. |

Bütün değişkenler [`.env.example`](.env.example)'da açıklamalarıyla durur;
özelliklerin bayrakları (`SKYNOTIFY_*`) varsayılan olarak kapalıdır ve
belgeleri aşağıdaki [bölüm dizininde](#bölüm-dizini).

**Sağlık uçları:**

| Uç | Yanıt |
|---|---|
| `GET /health` | süreç ayaktaysa her zaman `204` (liveness) |
| `GET /ready` | `204`; kapanırken, `KEYCLOAK_REALM_URL` realm'in bildirdiği issuer değilse (realm yanıt verdiyse), veritabanı yanıt vermezken ya da erişim kapısı `enforce` iken Redis kaynağının sözleşmesi tutmazsa `503` |
| `GET /ready?gate=skip` | aynısı, erişim kapısı hariç; imajın `HEALTHCHECK`'i (`skynotify-backend healthcheck`) bunu sorar |

SIGTERM'de servis HTTP'yi boşaltır, aldığı ama başlamadığı kuyruk satırlarını
geri verir, süren gönderimleri bitirir ve 25 saniyede çıkar: durdurma süresini
30 saniye verin. Ayrıntı: [`docs/health-and-shutdown.md`](docs/health-and-shutdown.md).

**İlk kullanım.** Keycloak'ta iki istemci gerekir:

- `skynotify` (`KEYCLOAK_CLIENT_ID`): izinler bu istemcinin rolleridir.
  Panele girmek için `skynotify:access`, işe göre kaynak rolleri
  (`skynotify:templates:read|write`, `skynotify:lists:read|write`,
  `skynotify:mails:read|write|send|approve` …; tam liste [API](#api)
  bölümünde). Token'ın `aud`'unda `skynotify` olmalıdır.
- `skynotify-backend` (`KEYCLOAK_SERVICE_CLIENT_ID`): gizli istemci, servis
  hesabı açık; `realm-management` istemcisinin `view-users` ve `view-clients`
  rolleri (grupları, üyeleri ve onaycıları okumak için).

SKY LAB realm'inde bunları [`e-skylab-keycloak`](https://github.com/skylab-kulubu/e-skylab-keycloak)
kurar. Bütün platformun birlikte kurulumu: [e-skylab](https://github.com/skylab-kulubu/e-skylab).
Panel arayüzü ayrı depodadır: [`skynotify-frontend`](https://github.com/skylab-kulubu/skynotify-frontend).

## Amaç

Notify, SKY LAB'in iletişim servisidir ([ADR 0070](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0070-communication-is-one-service-core-says-what-and-to-whom-the-service-picks-the-channel.md)): kulübün gönderdiği her
postanın ve uygulama içi bildirimin tek çıkış yeridir. Operatör panelden Mail
template'lerini yönetir, listelere, Keycloak gruplarına, Forms yanıtlayanlarına
ya da tek tek kişilere gönderir; gönderim yetkisi olmayanlar Mail onayına sunar.
Öteki servisler (core, Keycloak, Forms) giriş kodundan bilete kadar her işlem
postasını ve Bildirim'i buradan yollar. Notify kanalı, gönderen kutusunu,
zamanlamayı ve sınırları seçer; geri dönen postayı, çıkış kaydını, tercihi ve
rızayı uygular; açılma ve tıklamaları kişi bazında 90 gün tutar.

Şablonun gövdesi panelde JSX (React Email), görsel düzenleyici ya da HTML ile
yazılır ve sürümlenir; Notify konu, HTML ve düz metni saklar ve her alıcı için
Go şablonuyla doldurur. Depodaki şablonları Template seed
(`skynotify-frontend`'in `emails/` dizini) `PUT /v1/templates/by-key/{key}` ile yazar.

## Platformdaki yeri

```mermaid
flowchart LR
  FE["skynotify-frontend<br/>notify.yildizskylab.com"] -->|"/v1, kişi token'ı"| N["Notify<br/>skynotify-backend"]
  CORE["core-backend"] -->|"/v1/notifications, /v1/mail_tasks/single,<br/>/v1/account-erasures"| N
  KC["Keycloak SPI"] -->|"/v1/mail_tasks/single"| N
  FORMS["forms-backend"] -->|"/v1/mail_tasks/single,<br/>/v1/form_mail_sources"| N
  AC["account-center<br/>my.yildizskylab.com"] -->|"/v1/me/inbox,<br/>/v1/me/email-delivery"| N
  N -->|"JWKS, Admin REST"| KCS[("Keycloak")]
  N -->|"tracking/resolve, recipients/resolve,<br/>consents, teams, audiences"| CORE
  N -->|"haber kaydı okuma"| INS["inscribed (CMS)"]
  N -->|"SMTP, Graph sendMail,<br/>NDR okuma"| EXO["Exchange Online"]
  N --> PG[("PostgreSQL")]
  N -.->|"erişim kapısı (isteğe bağlı)"| R[("Redis")]
```

- core, Notify'ı Docker ağının içinden çağırır ([ADR 0016](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0016-ingress-vs-internal-dns.md)); herkese açık adres
  `https://api.yildizskylab.com/api/skynotify/…`.
- Platformdaki bütün depolar ve sahipleri: [e-skylab `docs/repositories.md`](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/repositories.md),
  mimari: [`docs/architecture.md`](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/architecture.md).

## Teknoloji

| Katman | Teknoloji |
|---|---|
| Dil | Go 1.27 (imaj `golang:1.27.5-alpine3.24` ile derlenir, `alpine` üzerinde koşar) |
| HTTP | Fiber v3 |
| Veritabanı | PostgreSQL (testlerde 17), pgx v5, sorgular sqlc 1.31 ile üretilir (`query.sql` → `internal/database`) |
| Göçler | golang-migrate v4, binary'ye gömülü (`db/migrations`) |
| Posta | go-mail (SMTP, STARTTLS), Microsoft Graph `sendMail`, Entra sertifikalı istemci (`internal/msauth`) |
| Kimlik | Keycloak: token yerelde doğrulanır (`internal/oidc`, JWKS önbelleği), Admin REST: gocloak v13; golang-jwt v5 |
| HTML | `html/template`, bluemonday (gövde temizleme) |
| Erişim kapısı | kendi kaydı (`account_blocks`, PostgreSQL) ya da core'un Redis'i (go-redis v9), `ACCOUNT_ACCESS_GATE_SOURCE`'a göre |
| Olaylar | RabbitMQ 4, [skykit-go](https://github.com/skylab-kulubu/skykit-go) `events` (CloudEvents, tekrar eleme, gecikmeli yeniden deneme, DLQ) |
| Yapılandırma ve günlük | viper, zerolog (JSON; skykit-go `obs/zerologobs`) |
| Gözlemlenebilirlik | skykit-go `obs`: OpenTelemetry izi (W3C `traceparent`), `X-Request-Id`, erişim satırı, HTTP histogramı |
| API belgesi | swag v2 (OpenAPI 3.1), Scalar arayüzü |
| Kapsayıcı | Docker çok aşamalı derleme, GHCR, Dokploy (Docker Swarm) |

## Mimari

```text
.
├── main.go                 # kompozisyon kökü: yapılandırma, göçler, rotalar, işçiler
├── serve.go                # dinleme ve kapanış sırası
├── healthcheck.go          # `skynotify-backend healthcheck` (imajın HEALTHCHECK'i)
├── queue_close_restored.go # `skynotify-backend queue-close-restored` (yedekten dönüş)
├── news_send.go, unsubscribe_link.go   # özellik bağlama yardımcıları
├── *_routes_test.go        # uçtan uca rota testleri (gerçek PostgreSQL)
├── query.sql, sqlc.yaml    # sqlc girdileri
├── db/migrations/          # golang-migrate dosyaları (.up/.down)
├── db/tasima/              # SkyMail → SkyNotify ad taşımasının tek seferlik SQL'i
├── docs/                   # ayrıntılı belgeler, swag çıktısı (docs.go, swagger.*), kimliksiz uçların OpenAPI'si
├── examples/               # hızlı başlangıç compose dosyası
├── internal/
│   ├── handlers/           # HTTP uçları ve iş kuralları
│   ├── middlewares/        # kimlik, rol, servis hesabı, erişim kapısı, Forms kaynağı
│   ├── mailer/             # dağıtıcı, işçiler, şeritler, bütçe, kapılar, SMTP/Graph göndericileri
│   ├── database/           # sqlc'nin ürettiği sorgular ve modeller
│   ├── migrations/         # göç çalıştırıcısı (advisory lock, baseline)
│   ├── keycloak/           # Admin REST istemcisi
│   ├── accessgate/         # paylaşılan hesap erişim kapısı (Redis)
│   ├── erasuretoken/       # servis uçlarının yerel JWKS denetimi
│   ├── tracking/, unsubscribe/   # takip ve tek tık çıkışın bağımsız parçaları
│   ├── bounce/, dsn/, bouncereader/  # NDR ayrıştırma, eşleme, kutu okuyucu
│   ├── consent/, teams/, news/   # core ve inscribed istemcileri
│   ├── msauth/             # Entra ID token'ları (Graph, XOAUTH2)
│   ├── health/             # hazırlık denetimi
│   └── apperrors/, requests/, requiredvars/, validator/, config/, ptr/, testpostgres/
└── pkg/validator/          # go-playground/validator sarmalayıcısı
```

- **Bağımlılık yönü:** `main.go` → `internal/handlers` → `internal/mailer`,
  `internal/database` ve dış istemciler (`keycloak`, `consent`, `teams`,
  `news`, `msauth`). `internal/database` yalnız sqlc'nin ürettiği koddur, elle
  değiştirilmez (`make sqlc`; CI `sqlc diff` ile denetler).
- **İstek yolu:** Fiber → `middlewares` (kimlik, erişim kapısı,
  `skynotify:access`, rol) → `handlers` → tek veritabanı işlemi; kuyruk
  satırları gönderimle aynı işlemde yazılır.
- **Gönderim yolu:** dağıtıcı kuyruktan kira ile satır alır, şerit ve bütçe
  kurallarını uygular, işçiye verir; işçi satırın kanalının göndericisine
  (SMTP ya da Graph) verir, sonucu yine kira sahibi olarak yazar
  ([`docs/gonderim-motoru.md`](docs/gonderim-motoru.md)).
- **Arka plan işleri** aynı süreçte koşar: içerik süpürmesi, takip ve hesapsız
  alıcı saklaması, NDR okuyucu, kutu süpürmesi. Saklama işleri ve NDR okuyucu
  çok replikada advisory lock ile tek süreçte koşar.

## Ana kavramlar

Terimler e-skylab [`CONTEXT.md`](https://github.com/skylab-kulubu/e-skylab/blob/main/CONTEXT.md)'dekilerdir.

| Terim | Notify'da |
|---|---|
| Mail template, System template, Template key | konu + HTML + düz metin; servisler sistem şablonunu anahtarıyla gönderir (`core.welcome`, `keycloak.*`) |
| Mail template version, Template seed | her yazım bir sürüm; seed operatörün değişikliğini sessizce ezmez ([ADR 0047](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0047-repo-and-skymail-both-write-mail-templates-no-silent-overwrite.md)) |
| Mailing list | iç liste ya da Keycloak grubu |
| Gönderim (`mail_tasks`), Teslim (`mail_queue` satırı) | bir gönderim, alıcı ve kanal başına bir kuyruk satırı |
| Mail onayı | yetkisi olmayanın gönderimi; `skynotify:mails:approve` onaylar, 7 gün sonra düşer |
| Notification, Notification type, Channel, Inbox item | core'un "ne oldu, kime" isteği; Notify kanalı (`email`, `inbox`) seçer |
| Message stream (`islem`, `duyuru`) | gönderen kutusunu ve kuralları seçer ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)) |
| Suppression | geri dönen posta ya da çıkış kaydı; hesap postası muaf ([ADR 0073](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0073-skymail-reads-bounces-from-its-own-sender-mailboxes-and-one-permanent-failure-suppresses.md)) |
| Tracked send, Open event | kişi bazında açılma ve tıklama ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)) |
| Team mail, Leader | Leader'ın kendi ekibine Mail onayıyla postası |
| News send | yayımlanmış haberin bir kitleye postası |
| Account erasure, Silinmiş kullanıcı | core'un silme komutu; Notify kişiyi her kayıttan temizler |

## API

- **Taban yol:** `/v1`; dışarıdan `https://api.yildizskylab.com/api/skynotify/v1`.
- **Belge:** servis `/docs`'ta Scalar arayüzünü ve `/docs/openapi.json`'da
  OpenAPI 3.1 belgesini sunar; dışarıdan
  `https://api.yildizskylab.com/api/skynotify/docs` ve
  `…/api/skynotify/docs/openapi.json`. Belge `make docs` ile üretilip depoya
  işlenir ([`docs/openapi.json`](docs/openapi.json)): swag'in `/v1` çıktısı
  ([`docs/swagger.json`](docs/swagger.json)) ile `/v1` dışı uçların elle yazılmış
  belgeleri (`docs/*-public.openapi.yaml`: durum, takip `/t/`, abonelikten çıkış
  `/u/`) birleşir; her işlemde `operationId` ve güvenlik şeması vardır ([ADR 0102](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0102-the-api-reference-lives-at-the-api-root-and-each-service-serves-its-own-openapi-document.md)).
  `api.yildizskylab.com` kökündeki ortak API belge sayfası (Scalar) bu belgeyi
  çalışma anında okur. Ayrıntı: [`docs/api-ve-kimlik.md`](docs/api-ve-kimlik.md#api-belgesi-docsopenapijson-adr-0102).
- **Hata gövdesi:** her hata `application/problem+json` (RFC 9457, [ADR 0010](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0010-rfc7807-not-dataresult.md));
  makinenin okuduğu `code` ve `params` uzantı üyesi olarak durur.
- **Kimlik:** kişi uçlarının token'ı yerelde doğrulanır (`internal/oidc`: realm'in
  JWKS'iyle imza, `iss`, `exp`, `typ`; istek başına Keycloak'a gidilmez); erişim kapısı ve
  `skynotify:access`'ten sonra uç kendi rolünü ister. Eksik rolde `403`,
  `params.missing_roles`.
- **Servis uçları (uygulama izni, [ADR 0101](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0101-service-to-service-endpoints-are-public-v1-routes-guarded-by-application-permissions.md)):** yalnız servis hesabı token'ı
  (`client_id` = `azp`) kabul edilir, rolü taşısa da kişi token'ı `403` alır.
  Hepsi `/v1`'dedir (eski `/internal/v1` yolları #167 ile kalktı) ve API
  belgesinde rolleriyle yazılıdır.

| Rol (`skynotify` istemcisi) | Ne açar |
|---|---|
| `skynotify:access` | `/v1`'in giriş kapısı |
| `skynotify:templates:read`, `:write`, `:system` | şablonlar; `:system` yalnız Template seed'in servis hesabında |
| `skynotify:lists:read`, `:write` | listeler |
| `skynotify:mails:read`, `:write`, `:send`, `:approve` | gönderimleri okuma, toplu gönderim, tek posta, Mail onayı; `:read` şablonları, bildirim türlerini, listeleri, bastırma listesini ve herkesin Mail onayı isteklerini de yalnız okur (karar onaycının, kabul/ret/yeniden sunma isteyenin) (DK her şeyi okur, hiçbir şey yazmaz: [ADR 0077](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0077-dk-reads-everything-and-writes-nothing.md)); bir kişide `:write` ve `:send` birlikte (ADMIN, YK) doğrudan gönderendir: haber gönderir, her gönderimi duraklatır/iptal eder (eski `skynotify:announcements:send` hiçbir şey açmaz) |
| `skynotify:suppressions:manage`, `skynotify:unsubscribes:reactivate` | bastırma listesi, çıkışı geri alma |
| `skynotify:audit:read` | hassas içerik açılış kaydı |
| `skynotify:notifications:send` | `POST /v1/notifications` (servis hesabı) |
| `skynotify:account:erase` | `PUT /v1/account-erasures/{request_id}` (`core-erasure` servis hesabı) |
| `skynotify:tracking:withdraw` | `PUT /v1/tracking-withdrawals/{sub}` (`core` servis hesabı; uyumluluk için duruyor) |

| Uç grubu | Yollar |
|---|---|
| Şablonlar | `/v1/templates`, `/v1/templates/by-key/{key}`, sürümler, taslaklar, zorunlu değişkenler |
| Listeler | `/v1/mailing_lists` |
| Gönderimler | `/v1/mail_tasks` (`/single`, `/form-source`, `/skip-count`, `/summary`, `/{id}/queue`, `/{id}/queue/{itemId}`, `/{id}/events`, `/{id}/tracking`, `/{id}/pause\|resume\|cancel\|retry-failed`) |
| Mail onayı | `/v1/mail_approvals` |
| Kaynaklar | `/v1/form_mail_sources`, `/v1/news_sends`, `/v1/me/team_audiences` |
| Bildirimler | `/v1/notifications`, `/v1/notification_types` |
| Kişinin kendi uçları | `/v1/me/inbox`, `/v1/me/devices`, `/v1/me/email-delivery` |
| Bastırma, kişi geçmişi ve posta takibi | `/v1/suppressions`, `/v1/recipients/history`, `/v1/mail_queue/{itemId}` |
| Servis uçları | `/v1/account-erasures/{request_id}`, `/v1/tracking-withdrawals/{sub}` |
| Kimliksiz | `/health`, `/ready`, `/docs`, `/t/o/{rt}`, `/t/c/{rt}/{lt}`, `/u/{belirteç}` |

Ayrıntı: [`docs/api-ve-kimlik.md`](docs/api-ve-kimlik.md) (hata gövdesi,
proxy ve IP, Keycloak rolleri, `/v1` token audience'ı).

## Olaylar

Notify, core'un hesap olaylarını okur ve biten silme işlemlerinin
sonucunu [olay sözleşmesine](asyncapi.json) göre core’a bildirir.
Posta ve bildirim istekleri HTTP ile gelir. Gönderim kuyruğu PostgreSQL'de
kalır (`mail_queue`).

- **Kuyruk:** `skynotify.core`, `core.events`'e yalnız `core.account.*` ile
  bağlı; quorum, teslim sınırı 5, DLQ `skynotify.core.dlq`, bekleme kuyrukları
  `skynotify.core.retry.10s|1m|10m|1h`, yeniden deneme exchange'i
  `skynotify.retry`. Topolojiyi ops kurar; Notify'ın RabbitMQ kullanıcısı
  (`skynotify_a`/`skynotify_b`, gece döner) yalnız `skynotify.core`'u okur,
  yeniden denemeler için `skynotify.retry` ve makbuzlar için
  `skynotify.events` üzerine yazar. Topolojiyi değiştirmez.
- **Tüketici:** [skykit-go](https://github.com/skylab-kulubu/skykit-go)
  `events` (core ve SkyMail'inkiyle aynı): CloudEvents 1.0'ı iki AMQP kipinde de
  okur. Silme isteği için yapılı JSON gerekir. Olayı `consumed_events`'e işleyicinin işlemiyle
  aynı veritabanı işleminde yazar (aynı `source` + `id` ikinci kez etki
  yapmaz; kayıt 30 gün), geçici hatayı süreç içinde 1 ve 5 sn sonra, sonra
  bekleme kuyruklarıyla dener, kalıcı hatayı hemen DLQ'ya yollar. Elle ack.
- **Ne yapılır:** `core.account.erasure_started` kişiyi hesap erişim
  kapısının kendi kaydına yazar (`account_blocks`, olayın işleminde; kim
  olursa olsun, kapının kipi ne olursa olsun;
  [`docs/account-access-gate.md`](docs/account-access-gate.md)). Bağın
  altına gelen başka bir `core.account` türü (core yayımlayınca
  `disabled`/`enabled`) Notify onu tanıyana dek ack'lenir ve `unknown_type`
  sayılır. Başka kaynak, başka şema sürümü ya da kişisiz veri DLQ'ya gider.
- **Açma:** `EVENTS_ENABLED=true` ve `RABBITMQ_HOST`, `RABBITMQ_PORT`,
  `RABBITMQ_VHOST`, `RABBITMQ_USERNAME`, `RABBITMQ_PASSWORD`
  (`RABBITMQ_TLS`, `RABBITMQ_CA_CERT_FILE`); dağıtımda OpenBao referansları.
  Broker düşükken servis çalışır, tüketici arkada yeniden bağlanır.
- **Ölçüler:** `GET /v1/metrics` (yalnız kabın içinden, 127.0.0.1): tüketicinin
  `skylab_events_*` aileleri, `skynotify_core_events_total{type,result}`,
  erişim kapısının sayaçları. `skylab_events_erasure_total` silme sonuçlarını
  (`erased`, `not_live`, `retry`) sayar. Tüketim açıkken `skylab_outbox_pending`
  bekleyen yanıtları gösterir. Yayın açıldığında en eski satırın yaşı ve
  gönderim başarılarıyla hataları da ölçülür.
- **Sözleşme testi:** `contracts/core.asyncapi.json` core'un belgesinin
  kopyasıdır, özeti `contracts/producers.json`'da sabittir;
  `TestProducerExamplesAreReadBySkyNotify` core'un `core.account.*`
  örneklerini Notify'ın çözücüsünden ve işleyicisinden geçirir. CI belgeyi
  `scripts/asyncapi` (e-skylab `tools/asyncapi` kopyası) ile denetler.

### Hesap silme ve makbuzlar

`core.account.erasure_requested` yalnızca istek ve kişi kimliklerini taşır.
Kaynak, yönlendirme anahtarı, şema ve veri doğrulanır. Tüketici, HTTP
ucunun kullandığı denetimle core'un silme kararını doğrular. Kişi
`account_blocks` tablosunda engellendikten sonra işlem başlar. Gönderimde
posta varsa o ana kadar yapılan iş kaydedilir. Tüketici aynı isteği tekrar
dener. Tamamlanana kadar makbuz ve yanıt yazılmaz.

HTTP ve olay aynı istek kilidini alır. Önceki makbuz varsa yanıt ondan
üretilir. Yoksa Notify kendi servis hesabıyla core'dan
`GET /v1/account-erasures/{request_id}` üzerinden adresleri okur ve istek
ile kişiyi doğrular. Adresler yalnız bellekte kullanılır. `410` yanıtı
işlemi yanıtsız bitirir. `404` isteği DLQ'ya yönlendirir. Geçici hatalarda
bekleme kuyrukları devreye girer.

Tüketim kaydı, silme, makbuz ve `skynotify_event_outbox` satırı aynı işlemde
kaydedilir. Yayıncı `skynotify.account.erasure_completed` yanıtını ayrı
bağlantıdan yollar ve satırı broker onaylayınca kaldırır. Yanıtın UUIDv5
kimliği, istek ve tetikleyen olayın kimliklerinden hesaplanır.
Aynı teslimin tekrarı aynı kimliği, core'un yeniden yayımı yeni bir
kimliği kullanır.

Önce şema ve izinler hazırlanır. İki hizmetin silme tüketicileri ve
yayıncıları doğrulandıktan sonra core'un çift yolu açılır.
`EVENTS_ERASURE_ENABLED` kapalıyken gelen silme isteği doğrudan
`skynotify.core.dlq` kuyruğuna gider. Erişim engeli olayı çalışmaya devam
eder. Geri dönüşte önce core'un olay üretimi durdurulur. Bekleyen işler
ve yanıtlar kontrol edilip tamamlandıktan sonra tüketim kapatılır.
SkyNotify bu olayı bilmeyen eski bir imaja alınmadan önce de core HTTP'ye
döner: eski imaj silme isteğini tanımadığı için onaylayıp atar, hata kuyruğu
ve alarm oluşmaz.

Adı geçen başka bir posta sırada ya da duraklatılmışsa silme bekler. Olayın
denemeleri yaklaşık 71 dakikada biter ve istek hata kuyruğuna düşer; core 48
saat cevap bekler. Operatör gönderimin bitmesini sağlar (sürdürür ya da iptal
eder), sonra mesajı hata kuyruğundan geri koyar.
`PUT /v1/account-erasures/{request_id}` geçiş boyunca kullanılabilir.
[Yedekten dönüşte tekrar](docs/data-lifecycle.md) hizmetin kendi komutuyla
da yapılabilir.

## Gözlemlenebilirlik

SKY LAB'ın iç gözlemlenebilirlik sözleşmesi, [skykit-go](https://github.com/skylab-kulubu/skykit-go)
`obs` ile (core ve SkyMail'deki gibi):

- **Günlük:** stdout'a satır başına bir JSON nesnesi: `time` (UTC, ms), `level`
  (`debug|info|warn|error`), `msg`, `service` (`OTEL_SERVICE_NAME`, yoksa
  `skynotify-backend`); istek ya da olay bağlamında `request_id`, `trace_id`,
  `span_id`. Kodun satırları zerolog'la (`obs/zerologobs`), skykit-go'nunkiler
  (erişim satırı, olay tüketicisi, temizlik) slog'la aynı alanları yazar.
  Bileşen adı `component`'tir (`auth`, `mailer`, `account_access_gate`);
  gönderim motorunun dağıtıcısı ve işçileri `part` (`dispatcher`, `worker`).
  Fiber'in açılış afişi yazılmaz: stdout'ta yalnız JSON satırı vardır.
- **Erişim satırı:** her isteğin sonunda bir satır (`msg` `http request`):
  `method`, `route` (rota şablonu, ör. `/t/o/:rt`; ham yol, sorgu ve IP hiç
  yazılmaz), `status`, `duration_ms`, `request_id`, `trace_id`; 5xx `error`.
  `/health`, `/ready` ve `/v1/metrics` satır yazmaz, izlenmez, ölçülmez.
- **İstek kimliği:** `X-Request-Id` yalnız `^[A-Za-z0-9._-]{1,128}$` ise kabul
  edilir, değilse yenisi üretilir; yanıta yazılır, core'a, inscribed'a ve
  Keycloak'a (servis token'ı, Admin REST) giden isteklere eklenir. Microsoft
  Graph ve Entra'ya (üçüncü taraf) ne `X-Request-Id` ne `traceparent` gider.
- **İz:** gelen `traceparent`'ın çocuğu olan sunucu span'i; core, inscribed ve
  Keycloak'a giden isteklerde istemci span'i ve `traceparent`; olay tüketicisi
  olayın `traceparent`'ının çocuğu olan `process skynotify.core` span'i.
  `tracestate` ve `baggage` taşınmaz. Span'lerde yol ve sorgu yoktur.
- **Ayar** standart OTel değişkenleriyle; hiçbiri zorunlu değil:
  `OTEL_EXPORTER_OTLP_ENDPOINT` (ör. `http://otel-collector:4318`, OTLP/HTTP)
  yoksa ya da `OTEL_TRACES_EXPORTER=none` ise hiçbir span süreçten çıkmaz ve
  hiçbir yere bağlanılmaz; kimlikler günlüğe ve giden `traceparent`'a yine
  girer. `OTEL_RESOURCE_ATTRIBUTES=deployment.environment.name=production`,
  `OTEL_TRACES_SAMPLER` (varsayılan `parentbased_always_on`).
- **Ölçüler:** `GET /v1/metrics`'e
  `http_server_request_duration_seconds{method,route,status_code}`,
  `http_server_active_requests` ve Go çalışma zamanının `go_*`, `process_*`
  aileleri eklendi.

## Yerel geliştirme

Araçlar: Go 1.27, Docker (veritabanı ve testler için), isteğe bağlı sqlc 1.31.1
ve golang-migrate CLI (`make deps` kurar). OpenAPI üretici `swag` `go tool`
ile gelir.

```bash
cp .env.example .env            # değerleri doldurun; .env git'e girmez
docker run --rm -d --name skynotify-db -p 5432:5432 \
  -e POSTGRES_USER=skynotify -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=skynotify \
  postgres:17-alpine
DATABASE_MIGRATIONS_MODE=apply make run   # go run . ; http://localhost:3000/docs
```

| Komut | Ne yapar |
|---|---|
| `make run` | `go mod tidy` ve `go run .` (`.env`'i okur) |
| `make build-prod` | `CGO_ENABLED=0` binary |
| `make docs` | `swag fmt` + `swag init --v3.1` → `docs/` |
| `make sqlc` | `query.sql` + `db/migrations` → `internal/database` |
| `make create-migration` | yeni `.up/.down` çifti (`Europe/Istanbul` zaman damgası) |
| `make migrate-up`, `make migrate-down` | göçleri CLI ile elle uygular |

`compose.dev.yml` imajı yerelde derler ve dış `skylab` Docker ağına bağlanır
(`docker network create skylab`); veritabanı o ağda `postgres` adıyla aranır.

**Ortam değişkenleri:** zorunlular yukarıdaki tabloda; özellik bayrakları
belgeleriyle:

| Konu | Değişkenler | Belge |
|---|---|---|
| Gönderim ve kuyruk | `MAIL_SENDER`, `MAIL_QUEUE_LEASE`, `SKYNOTIFY_RATE_PER_MINUTE`, `SKYNOTIFY_DAILY_RECIPIENT_BUDGET`, `SKYNOTIFY_THROTTLE_PAUSE`, `SKYNOTIFY_FAILURE_PAUSE_COUNT`, `SKYNOTIFY_FAILURE_PAUSE_PERCENT` | [gonderim-motoru](docs/gonderim-motoru.md) |
| Gönderen şeritleri | `SKYNOTIFY_SEND_HESAP\|BILGI\|DUYURU`, `SKYNOTIFY_FROM_*`, `GRAPH_*`, `SMTP_REPLY_TO`, `SKYNOTIFY_LIST_UNSUBSCRIBE` | [gonderim-motoru](docs/gonderim-motoru.md) |
| Geri dönen posta | `SKYNOTIFY_BOUNCE_READER`, `SKYNOTIFY_BOUNCE_MAILBOXES` | [geri-donen-posta](docs/geri-donen-posta.md) |
| Amaç, rıza, tercih, çıkış | `SKYNOTIFY_MAIL_PURPOSE`, `SKYNOTIFY_PROMOTIONAL`, `SKYNOTIFY_LIST_CONSENT`, `SKYNOTIFY_BULK_PREFERENCE`, `SKYNOTIFY_UNSUBSCRIBE_*`, `CORE_URL` | [amac-riza-ve-cikis](docs/amac-riza-ve-cikis.md) |
| Gönderim kaynakları | `SKYNOTIFY_NEWS_*`, `SKYNOTIFY_TEAM_SEND`, `SKYNOTIFY_FORMS_SOURCE_*` | [gonderim-kaynaklari](docs/gonderim-kaynaklari.md) |
| İçerik ve saklama | `MAIL_CONTENT_RETENTION_DAYS`, `SENT_CONTENT_VIEWS_RETENTION_DAYS`, `SKYNOTIFY_RECIPIENT_RETENTION*` | [icerik-ve-saklama](docs/icerik-ve-saklama.md) |
| Takip | `SKYNOTIFY_TRACKING*` | [takip](docs/takip.md) |
| Kimlik ve proxy | `KEYCLOAK_*`, `V1_TOKEN_AUDIENCE_MODE`, `TRUSTED_PROXY_RANGES`, `SKYNOTIFY_UI_URL` | [api-ve-kimlik](docs/api-ve-kimlik.md) |
| Erişim kapısı | `ACCOUNT_ACCESS_GATE_MODE`, `ACCOUNT_ACCESS_GATE_SOURCE`, `ACCOUNT_ACCESS_REDIS_*` | [account-access-gate](docs/account-access-gate.md) |
| Olaylar | `EVENTS_ENABLED`, `RABBITMQ_*` | [Olaylar](#olaylar) |
| Göçler | `DATABASE_MIGRATIONS_MODE`, `DATABASE_MIGRATIONS_URL`, `DATABASE_MIGRATIONS_BASELINE_VERSION` | [database-migrations](docs/database-migrations.md) |

Geçersiz değer açılışı durdurur; hata değeri değil değişkenin adını yazar.

## Test

```bash
go test ./...
```

Entegrasyon testleri kendi geçici PostgreSQL (`postgres:17-alpine`) ve Redis
(`redis:7-alpine`) konteynerlerini Docker ile açar (`internal/testpostgres`);
Docker yoksa atlanır. Rota testleri kökteki `*_routes_test.go` dosyalarındadır.
Testler hem UTC'de hem `Europe/Istanbul`'da geçmelidir.

## CI

[`checks.yml`](.github/workflows/checks.yml), tek zorunlu denetim `gate`:

- `static`: `gofmt`, `go vet`, `sqlc diff`, imajın derlediği gibi `go build`; aynı işte
  OpenAPI belgesi: yeniden üretip farkı kırmızı sayar, e-skylab'ın OpenAPI kapısıyla denetler.
- `events`: `asyncapi.json`'u AsyncAPI ayrıştırıcısıyla ve örneklerini şemalarına karşı denetler, core'un belgesinin kopyasını sabit özetiyle karşılaştırır.
- `test`: `go test` üç paralel işte (`handlers`, kök paket, geri kalan);
  atlanan tek bir test bile işi düşürür (Docker'sız kalan test yeşil görünmesin).
- Kipler: main'e PR **fast** (yalnız Markdown ya da `LICENSE` değiştiyse Go işleri
  koşmaz; `full-ci` etiketi her şeyi koşturur), main push'u **full**;
  production'a giden ağacı main zaten yeşil test ettiyse **tested** (hiçbir şey
  yeniden koşmaz). main push'u da **tested** olur: ağacını bütün işleriyle yeşil
  bir koşu zaten test ettiyse (dalı main'le güncel PR'ın koşusu: GitHub'ın birleşim
  commit'i PR başının ağacıdır, adım "The pull request's head is the tested tree";
  ya da dalın elle koşusu). Aynı ağaç iki kez test edilmez.
- Önbellek: modül ve derleme önbelleği main push'unda kaydedilir, her iş
  `restore-keys` ile en yakınından başlar. Bir dalın yeni elle koşusu eskisini
  iptal eder (main ve production hariç).

## Dağıtım

- **Dal modeli:** iş `main`'e PR ile girer; yayın `main` → `production` tek squash
  commit'tir.
- **İmaj:** [`ghcr.yml`](.github/workflows/ghcr.yml) e-skylab'ın ortak iş akışını
  ([ADR 0103](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0103-products-are-versioned-with-semver-and-a-release-tags-the-image-built-once-on-main.md)) çağırır: main push'unda imajı iki platform için bir kez derler
  (`sandbox`, `sha-<7>`; SBOM ve provenance) ve sandbox'ı Dokploy'a dağıtır.
  `production` push'unda aynı ağacı yeşil test etmiş main imajını yeniden
  derlemeden `production` ve `sha-<7>` olarak etiketler; böyle bir imaj yoksa
  (doğrudan production'a hotfix) derler. production'ın imaj alanı özete
  sabittir; dağıtımı yayın sihirbazı yapar.
- **Sürüm:** yayın sihirbazı production'da koşan özeti doğruladıktan sonra
  `vX.Y.Z` Release'ini açar; [`surum.yml`](.github/workflows/surum.yml) aynı
  imaja `vX.Y.Z` (ve `vX.Y`, `vX`, `latest`) ekler. PR başlıkları Conventional
  Commits biçimindedir ([`pr.yml`](.github/workflows/pr.yml)); not ve sürüm
  bunlardan hesaplanır.
- **Çalışma:** Dokploy (Docker Swarm) start-first günceller: yeni görev açılır,
  sağlıklı olunca eski durur. Kuyruk kirası çift gönderimi önler; göçler
  expand/contract kuralına uyar ([`docs/database-migrations.md`](docs/database-migrations.md)).
  Sırlar OpenBao'da durur, Dokploy'da yalnız referansları vardır ([ADR 0049](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0049-secrets-live-in-openbao-and-services-hold-references.md)).
- Yedekten geri yükleme `MAIL_SENDER=paused` ile başlar
  ([`docs/data-lifecycle.md`](docs/data-lifecycle.md#backup-and-restore)).

## Güvenlik ve kişisel veri ilkeleri

- **IP saklanmaz:** günlükler istemcinin adresini ve User-Agent'ını yazmaz,
  gerekirse yalnız sınıfını (`loopback`, `private`, `public` …). Takip uçları
  IP'yi hiç okumaz; ham UA ve Referer saklanmaz.
- **Günlükte kişi yok:** adres, ad, `sub`, token ve rapor metni yazılmaz; sayılar
  ve kodlar yazılır.
- **Saklama süreleri (koddaki varsayılanlar):** gönderilen içerik 365 gün
  (`MAIL_CONTENT_RETENTION_DAYS`), hassas içerik açılış kaydı 730 gün, kişi bazında
  açılma/tıklama 90 gün, kutu öğesi en çok 90 gün, tekrar anahtarı 72 saat,
  bounce kaydı 1 yıl, bastırma kaldırma ve çıkış geri alma kaydı 3 yıl, posta
  eki yalnız gönderilene kadar. Hesapsız alıcıların adresleri içerik süresi
  dolunca boşalır.
- **Hesap silme:** core'un komutu kişinin kuyruk satırlarını, bastırma ve çıkış
  kayıtlarını, takip olaylarını, kutu öğelerini ve okuma kayıtlarını temizler;
  sayılar bozulmaz, kişi `Silinmiş kullanıcı` olur
  ([`docs/data-lifecycle.md`](docs/data-lifecycle.md#account-erasure)).
- **Bağlantı ve belirteçler:** çıkış belirteci adresi XChaCha20-Poly1305 ile
  şifreli taşır, URL'de açık adres yoktur; `/u/` ve `/t/` çerez, oturum ya da
  betik kullanmaz, `no-store` ve `no-referrer` döner. Takip belirteci ve çıkış
  bağlantısı API'de hiç sunulmaz.
- **Sırlar** yalnız ortamdan gelir (production'da OpenBao referansı); repoda
  yalnız [`.env.example`](.env.example) vardır.
- **Güvenlik açığı bildirimi:** açığı herkese açık issue olarak yazmayın;
  `info@yildizskylab.com` adresine bildirin.

## Katkı

- `main`'den dal açın, PR'ı `main`'e verin; PR'lar squash ile birleştirilir
  (main'deki commit başlıkları `(#PR)` ile biter).
  Kod sahibi: [`.github/CODEOWNERS`](.github/CODEOWNERS).
- Commit ve PR başlıkları Türkçe, kısa ve ne değiştiğini söyler; PR gövdesi
  neden ve nasıl test edildiğini yazar.
- Kod değişikliği test ister; `gofmt`, `go vet` ve `sqlc diff` temiz olmalı.
  Sorgu ya da göç değiştiyse `make sqlc`, uç değiştiyse `make docs` çalıştırın.
- Göçler önce ekler (expand); düşürme ve yeniden adlandırma, çalışan hiçbir kod
  okumadığında sonraki bir sürümde yapılır (contract).

### Katkıda bulunanlar

<a href="https://github.com/skylab-kulubu/skynotify-backend/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=skylab-kulubu/skynotify-backend" />
</a>

<sup><sub>[contrib.rocks](https://contrib.rocks) ile yapıldı.</sub></sup>

## Ayrıntılı belgeler

| Belge | Konu |
|---|---|
| [`docs/api-ve-kimlik.md`](docs/api-ve-kimlik.md) | hata gövdesi, API belgesi, ters proxy ve IP, Keycloak rolleri ve Admin REST, `/v1` token audience'ı |
| [`docs/hesap-silme-ve-tek-posta.md`](docs/hesap-silme-ve-tek-posta.md) | hesap silme ucu, kayıt bırakmayan posta, `Idempotency-Key`, posta eki |
| [`docs/gonderim-motoru.md`](docs/gonderim-motoru.md) | `MAIL_SENDER`, kanallar ve SMTP hataları, gönderen şeritleri (Graph, XOAUTH2), kuyruk kirası, öncelik, bütçe, kısma, görev işlemleri, olaylar, kişi geçmişi, yeniden deneme |
| [`docs/geri-donen-posta.md`](docs/geri-donen-posta.md) | NDR okuyucu, eşleme, bastırma listesi, kişinin kendi ucu |
| [`docs/amac-riza-ve-cikis.md`](docs/amac-riza-ve-cikis.md) | gönderim amacı ve kategori, tanıtım ve hesapsız alıcı rızası, toplu postada tercih, tek tık çıkış ucu |
| [`docs/gonderim-kaynaklari.md`](docs/gonderim-kaynaklari.md) | haberden gönderim, ekip postası, Forms kaynağı, serbest duyuruda alıcının adı |
| [`docs/notifications.md`](docs/notifications.md) | `POST /v1/notifications` ve Bildirim türleri |
| [`docs/inbox.md`](docs/inbox.md) | uygulama içi kutu, `/v1/me/inbox` |
| [`docs/devices.md`](docs/devices.md) | anlık bildirim için cihaz kaydı, `/v1/me/devices` |
| [`docs/icerik-ve-saklama.md`](docs/icerik-ve-saklama.md) | gönderilen içerik, hesapsız alıcıların saklaması |
| [`docs/takip.md`](docs/takip.md) | açılma ve tıklama takibi, sistem ve operatör postaları, raporlar, saklama, core sözleşmesi |
| [`docs/delivery-failures.md`](docs/delivery-failures.md) | teslim hatası sınıfları, belirsiz satırlar, yeniden deneme |
| [`docs/data-lifecycle.md`](docs/data-lifecycle.md) | şablon ve liste yaşam döngüsü, kişisel veri, hesap silme, yedek ve geri yükleme |
| [`docs/database-migrations.md`](docs/database-migrations.md) | göçler, expand/contract, baseline, ad taşıması, `DATABASE_URL` havuzu |
| [`docs/health-and-shutdown.md`](docs/health-and-shutdown.md) | sağlık uçları, Swarm health check, kapanış |
| [`docs/account-access-gate.md`](docs/account-access-gate.md) | hesap erişim kapısı: kip, kaynak (Redis, kendi kayıt), hesap silmede kişinin doğrulanması, Redis'ten geçiş |

### Bölüm dizini

Bu README eskiden bütün ayrıntıyı taşıyordu; kod, göç ve belge yorumlarındaki
`README, "…"` göndermeleri o bölümlerin adını anar. Her bölüm aynı adla şu
belgededir:

| Bölüm | Belge |
|---|---|
| Hata gövdesi (RFC 9457); API belgesi (`/docs/openapi.json`); Ters proxy ve istemci IP'si; Keycloak; `/v1` token audience'ı | [api-ve-kimlik](docs/api-ve-kimlik.md) |
| Health endpoints | [health-and-shutdown](docs/health-and-shutdown.md#in-short) |
| Hesap silme; Kayıt bırakmayan posta (`erase_after_send`); Tek postada tekrar anahtarı (`Idempotency-Key`); Posta eki | [hesap-silme-ve-tek-posta](docs/hesap-silme-ve-tek-posta.md) |
| Mail göndericisi (`MAIL_SENDER`); Kanallar; Gönderen şeritleri (Bounce eşlemesi, Graph'ın yanıtı, Tek tık çıkış başlığı); Mail kuyruğu kirası; Öncelik şeritleri; Gönderim bütçesi; Kısma ve görev düzeyinde işlemler (Gönderim olayları, Kişi geçmişi, Başarısızları yeniden dene) | [gonderim-motoru](docs/gonderim-motoru.md) |
| Geri dönen posta ve bastırma listesi | [geri-donen-posta](docs/geri-donen-posta.md) |
| Gönderim amacı ve kategori; Tanıtım postası ve hesapsız liste alıcısı; Toplu postada tercih; Tek tık çıkış ucu | [amac-riza-ve-cikis](docs/amac-riza-ve-cikis.md) |
| Bildirimler | [notifications](docs/notifications.md#kısaca) |
| Haberden gönderim; Ekip postası (Ekip postasında geri dönüş); Forms kaynaklı alıcı snapshotı; Serbest duyuruda alıcının adı | [gonderim-kaynaklari](docs/gonderim-kaynaklari.md) |
| Uygulama içi kutu | [inbox](docs/inbox.md#kısaca) |
| Gönderilen içerik; Hesapsız alıcıların saklaması | [icerik-ve-saklama](docs/icerik-ve-saklama.md) |
| Açılma ve tıklama takibi; Sistem postaları; Operatör postaları; Piksel, tıklama ve raporlar ("Kim okur"); Geri alma; Saklama; core sözleşmesi | [takip](docs/takip.md) |
| Veritabanı migration'ları; Veritabanı bağlantıları (`DATABASE_URL`) | [database-migrations](docs/database-migrations.md) |

## Lisans

[MIT](LICENSE).
