# Açılma ve tıklama takibi

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Açılma ve tıklama takibi (`SKYNOTIFY_TRACKING`)

Kişi bazında açılma ve tıklama takibi. **Varsayılan kapalı.** Bu sürümde takip verisi, SMTP anında
yerleştirme, kimliksiz piksel/tıklama, yetkili okuma uçları, core'dan geri
alma ucu ve saklama işi vardır. core tercihleri/rolleri ve
aydınlatma metni tamamlanmadan hiçbir ortamda bayrak açılmaz. `on` geçerli adreslerle başlatılabilir,
ancak bu bir açılış izni değildir.

**Her posta takipli (2026-11-24'ten beri, [ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)).** Takip uygulanan
gönderimde her alıcı takip edilir: hesabı olmayan adres (liste, Forms,
konuk), Member olmayan ve daha önce itiraz etmiş kişi de. core'un
`tracking:resolve` yanıtındaki "hayır" yalnız etkin olmayan hesap
(`inactive`) ve core'un işletme freni (`COMMUNICATION_TRACKING_MODE=opt_in`)
içindir; SkyNotify core'un hayırını nedeni ne olursa olsun uygular. Keycloak
ya da core yanıt vermezse, ya da kişi yanıtta yoksa, alıcı yine takip
edilir. Bu yüzden yeni satırlara `no_account` ve `preference_unavailable`
yazılmaz (eski satırlarda kalır). Geri alma ucu bir sürüm daha `204` döner
ama hiçbir şey silmez (aşağıda). Daha önce geri alınmış (belirteci kapalı)
eski postalara geriye dönük bir şey yapılmaz. Kesin acil kapatma yalnız
`SKYNOTIFY_TRACKING*` bayraklarıdır: core'un freni yalnız core'a ulaşıldığında
tutar, core'a ulaşılamazsa gönderim takipli gider.
Bilinen durum: Keycloak'ta devre dışı bırakılmış ama kulüp üyesi olmayan
hesap, adresle gönderilen postada takipli kalır (SkyNotify yalnız etkin hesap
arar, core yalnız kulüp üyelerinin devre dışı olduğunu görür).

**Saklama süresi: kişi bazındaki açılma ve tıklama
kayıtları alıcının postasının gittiği andan (`sent_at`) 90 gün
(`tracking.EventRetentionDays` = 90) tutulur**, sonra anonimleşir: saklama
işi gönderimin kişisiz toplamını yazar, olayları siler ve alıcının
belirtecini siler (`tracking_token` NULL; bağlantılar kendi belirteçleriyle
yönlendirir);
kişiye geri götüren bir şey (özet, sıra numarası) kalmaz. IP hiç
okunmadığı için saklanacak ya da silinecek IP yoktur. Kişisiz toplam her
gönderimde tutulur: en az 10 takipli alıcıda süresiz; 10'dan azda
gönderimin oluşturulmasından 1 yıl sonra, içeriğiyle birlikte silinir.
Bağlantılar 1 yıl yönlendirir; 90 günden sonraki tıklama kişiye yazılmaz.
Olay yazımı, raporlar ve saklama işi aynı sabiti kullanır.

| Değişken | Varsayılan | Anlamı |
|---|---|---|
| `SKYNOTIFY_TRACKING` | `off` | `off` ya da `on`; başka değer açılışı durdurur |
| `SKYNOTIFY_TRACKING_SYSTEM` | `off` | servislerin postaları (hesap ve işlem postaları, bildirimler): `off` ya da `on`; başka değer açılışı durdurur; yalnız `SKYNOTIFY_TRACKING=on` iken etkili (aşağıda, "Sistem postaları") |
| `SKYNOTIFY_TRACKING_OPERATOR` | `off` | panelin (operatörün) gönderimleri: `off` kutuyla (yalnız isteyen), `on` her zaman takipli, kutu yok; başka değer açılışı durdurur; yalnız `SKYNOTIFY_TRACKING=on` iken etkili (aşağıda, "Operatör postaları") |
| `SKYNOTIFY_TRACKING_BASE_URL` | yok | `/t/`'nin herkese açık adresi (`https://api.yildizskylab.com/api/skynotify`); yalnız https, kimlik bilgisi, sorgu ve parça yok; `on` iken zorunlu |
| `CORE_URL` | yok | core'un Docker ağındaki adresi (`http://core-backend:8080`); `on` iken zorunlu |
| `SKYNOTIFY_TRACKING_RETENTION` | `off` | saklama işi: `off`, `dry-run`, `apply` ya da `purge`; başka değer açılışı durdurur; `purge` için `SKYNOTIFY_TRACKING=off` zorunlu |
| `SKYNOTIFY_TRACKING_RETENTION_MAX_ROWS` | `50000` | saklama freni: bir apply'da kapanacak belirteç, silinecek olay ya da boşalacak bağlantı sınırı (1–10.000.000); başka değer açılışı durdurur |

Hatalı adres, değeri değil değişkeni söyleyerek açılışı durdurur. Açılışta
`open and click tracking (SKYNOTIFY_TRACKING)` satırı kipi ve adresleri,
`open and click tracking of system mail (SKYNOTIFY_TRACKING_SYSTEM; …)` satırı
sistem postalarının geçerli kipini (`mode`) ve istenen değeri (`requested`),
`open and click tracking of every operator send (SKYNOTIFY_TRACKING_OPERATOR; …)`
satırı aynısını operatör postaları için,
`open and click tracking retention (SKYNOTIFY_TRACKING_RETENTION)` satırı
saklama kipini, `event_retention_days` ve `max_rows` değerini yazar.

- **Kim takip edilir (gönderim kuyruğa yazılırken sabitlenir):** bayrak açık;
  gönderim `tracking: true` istedi (`POST /v1/mail_tasks`, bir kişinin
  `POST /v1/mail_tasks/single` gönderimi, listeye ya da kişilere Mail onayı
  isteği). Şablon ve şerit fark etmez: System ya da hassas şablon
  (`mail_task_content_sensitive()`, içerik panelinin tek tanımı; kişilere
  giden gönderimde içeriği hakkında bir şey söylemeyen şablon hassas
  sayılır) yalnız piksel alır, hiçbir bağlantısı yeniden yazılmaz: tek
  kullanımlık bağlantı yönlendirmeden geçmez. Servislerin postaları bu
  kurala değil `SKYNOTIFY_TRACKING_SYSTEM`'e bağlıdır (aşağıda, "Sistem postaları"); `SKYNOTIFY_TRACKING_OPERATOR=on`
  iken bir kişinin her gönderimi istese de istemese de takip edilir ve bu
  paragrafın bağlantı kuralı yerine "Operatör postaları"ndaki geçer
  (aşağıda). Bayrak kapalıyken alan yok sayılır: yanıt, gönderim ve onay
  isteği `tracking: false` der, satırlara neden yazılmaz. Sonra alıcının Keycloak `sub`'ı biliniyor
  (`recipient_sub`: Keycloak grubu üyeleri ve kişilere tek tek gönderimde
  adresten bulunan hesap, aşağıda) ve core izin veriyor.
  core'a gönderimin veritabanı işlemi **başlamadan önce** sorulur (Mail
  onayında istek kilitlenmeden önce, grup üyeleriyle birlikte); SkyNotify core'u
  hiçbir zaman işlem ya da kilit tutarken beklemez. O yanıtta olmayan kişi
  (sorulmamış, ör. yanıt gelmemiş) ve `sub`'ı bilinmeyen alıcı da takip
  edilir; takip edilmeyen yalnız core'un hayır dediği kişidir.
  Takip edilen satır 16 baytlık rastgele bir belirteç alır
  (`mail_queue.tracking_token`); edilmeyen satır nedenini
  (`tracking_skip_reason`): 2026-11-24'ten beri yalnız core'un nedeni (`inactive`;
  core'un freni `tracking_off` burada `not_allowed` olur; daha önce core'un
  `preference_off`/`not_member`'ı da aynen yazılır) ya da `flag_off`.
  `no_account` ve `preference_unavailable` yalnız eski satırlardadır. Gönderim
  takip istemediyse ya da takip edilemezse (`tracking: false`) ikisi de
  boştur. (`transactional` kısıtta duruyor, yazılmıyor.)
- **Kişilere tek tek gönderim:** gönderim formunun
  kişileri (`/single`) ve kişilere Mail onayı isteği de takip isteyebilir;
  her alıcı yukarıdaki kuralla tek tek değerlendirilir. Bu kişiler adresle
  gelir; hesapları gönderimin veritabanı işlemi **başlamadan önce** (onayda
  istek kilitlenmeden önce) Keycloak'ta aranır: realm'in tam e-posta araması
  (`GET /admin/realms/<realm>/users?email=…&exact=true&max=2`), yalnız
  birincil `email` alanı, büyük/küçük harf duyarsız tam eşitlik, kullanıcı
  etkin ve `emailVerified=true`. Tam bir eşleşme yoksa (ya da birden fazla
  varsa) hesapsız takip edilir; okul adresi gibi ikincil öznitelikler okunmaz.
  İnternal listenin ve grubun adres-yalnız alıcıları aranmaz, hesapsız takip
  edilir. Realm
  `duplicateEmailsAllowed=false` (e-skylab-keycloak `account-center-realm.json`,
  uzlaştırıcı doğrular). Arama en çok 5 eşzamanlı, gönderim başına toplam
  5 saniye; Keycloak'ın yanıtlamadığı adres hesapsız takip edilir,
  gönderim durmaz (`"event":"tracking_accounts_unavailable"` satırı adres
  yazmaz, yalnız sayar). Bulunan hesap satırın `recipient_sub`'ı olur ve core
  ona grup üyeleri gibi sorulur; geri alma ve hesap silme bu satırları da
  kapsar. Servis hesabı Keycloak'ta kullanıcı okuyabilmeli (`view-users`;
  `GET /users/{id}` için zaten gerekiyor). Takip isteyen ve alabilen
  `/single` gönderimi toplu şeride girer (operatör postası). Bir servisin token'ıyla gelen
  `/single` (Keycloak, core, Forms: hesap ve işlem postaları) takip isteyemez:
  alan yok sayılır, posta sistem şeridinde kalır ve yalnız
  `SKYNOTIFY_TRACKING_SYSTEM=on` iken takip edilir (aşağıda). Forms kaynağı
  gönderimi takip istemez, `tracking: false` der; yalnız
  `SKYNOTIFY_TRACKING_OPERATOR=on` iken takiplidir ("Operatör postaları").
- **core'a ulaşılamazsa** (5 saniye, hata ya da sözleşme dışı yanıt) o
  gönderimde herkes takip edilir, gönderim durmaz.
  Uyarı satırı `"event":"tracking_preferences_unavailable"` (`"cause":"core"`
  ya da sorulmadıysa `"not_asked"`) gönderim kimliğini ve kişi sayısını yazar,
  kimseyi adlandırmaz.
- **Bağlantılar:** takip edilen satırı olan, şablonu System ya da hassas
  olmayan gönderimde, bütün alıcıların
  postasında aynı olan `http`/`https` bağlantıları (sırayla, en çok 100)
  kendi 8 baytlık belirteçleriyle `mail_task_links`'e yazılır. Değişkenle
  kişiselleşmiş bağlantı (alıcıdan alıcıya değişen), `mailto:`, `tel:`, `#…`,
  göreli adres, kullanıcı bilgili ya da 2048 karakterden uzun adres, boşluk
  ya da denetim karakteri taşıyan adres, yolunda `communication-preferences`
  ya da `unsubscribe` geçen adres (core'un çıkış bağlantısı, my.'nın tercih
  sayfası), SkyNotify'ın kendi `/t/` adresleri ve `data-skynotify-notrack`
  öznitelikli bağlantı kaydedilmez, postada olduğu gibi kalır.
  `List-Unsubscribe` başlığına dokunulmaz. **İstisna:** tek alıcılı (ya da
  tek postası işlenebilen) gönderimde karşılaştıracak başka posta olmadığı
  için değişkenle kişiselleşmiş bağlantılar da kaydedilir ve yeniden yazılır;
  `mail_task_links.url` o kişiyi adlandırabilir. Hesap silme, yalnız kişiye
  giden gönderimin bağlantılarını boşaltır.
- **Her `<a>` ayrı bağlantıdır**: bağlantının
  kimliği "(adres, o adresin postadaki kaçıncı `<a>`'sı)". Aynı adrese giden
  iki düğme iki satır, iki belirteç; `UNIQUE (task_id, url)` kalktı
  (göç `20261206200000`). Bir adresin `<a>` sayısı postadan postaya farklıysa
  (koşullu blok) o adresin yalnız her postada aynı yazıyla duran `<a>`'ları
  sayılır; ötekiler (iki ayrı düğme olabilir) yönlendirilmez. `data-skynotify-notrack` işaretli `<a>` sayılmaz, sırayı da
  kaydırmaz. Bu göçten önce kaydedilmiş gönderimin satırı (`label_source`
  boş) adresinin her `<a>`'sıdır, eskisi gibi.
- **Bağlantının adı:** `label` `<a>`'nın görünen metni (boşluklar
  sadeleşir, `aria-hidden="true"` öğenin içi alınmaz, en çok 200 karakter),
  metin yoksa içindeki ilk `<img alt>`. `label_source`: `text`, `alt`,
  `none` (alt metinsiz görsel) ya da `personal` (metin alıcıdan alıcıya
  değişiyor: saklanmaz, ön yüz hedefi gösterir). Tek postalı gönderimde metin
  şablondan alınır (yer tutucular olduğu gibi, ör. `{{.FullName}} profili`):
  şablonun aynı adrese giden `<a>`'larından metni postadakine uyan tek `<a>`
  (sırasıyla değil; koşullu blok sırayı kaydırır). Şablonun yazmadığı
  bağlantı (değişkenden gelen) ya da birden çok `<a>`'ya uyan `personal`.
  `<br>` ve blok öğeleri kelimeleri ayırır.
- **Bağlantının rolü:** `content` (postanın kendi bağlantısı) ya da `system`
  (temanın `data-skynotify-link="system"` ile işaretlediği). Gövde temanın
  çerçeve işaretini (`data-skynotify-frame`) taşıyorsa tema bağlantıları
  zaten izlenmez, sayılan her bağlantı `content`; tema hiç yoksa (temasız
  HTML şablonu) `content`; tema imzası (`data-skip-in-text` öğesi ve
  `t-muted` sınıflı alt bilgi bağlantısı) var ama çerçeve işareti yoksa
  (çerçeve işareti gelmeden önce işlenmiş şablon) rol boş kalır, sezgiyle `system`
  yazılmaz.
- **Tıklama sayıları yalnız postanın bağlantılarından:** `unique_clickers`,
  serideki `likely_human_clicks`/`automated_clicks`, kişi raporunda
  `last_clicked_at` ve `clicked` süzgeci, Kişi geçmişinde `tracking.clicks`
  ve `last_clicked_at`, saklanan toplamın `unique_clickers`'ı ve onaylanan
  isteğin `clicked`'ı yalnız `role = content` bağlantıya tıklamayı sayar.
  Bağlantısı olup hiçbirinin rolü olmayan gönderimde (bu göçten önceki ya
  da tema bağlantıları ayırt edilemeyen) bu sayılar `null`. Sistem
  bağlantısına tıklama yine "açtı" çıkarımına girer. Eski sayıma dönüş yok.
- **Yerleştirme SMTP anında:** saklanan `body_html` değişmez (içerik paneli
  pikselsiz gösterir; operatörün bakması alıcı adına açılma sayılmaz).
  Belirteci açık satırın postası relay'e giderken `<body>`'nin hemen
  arkasına 1×1 piksel (`<base>/t/o/<belirteç>`) alır, kayıtlı bağlantılar
  `<base>/t/c/<belirteç>/<bağlantı>` olur; başka hiçbir bayt değişmez,
  altlığa cümle ya da bağlantı eklenmez. Düz metin değişmez. Belirteci
  kapalı satır (`tracking_disabled_at`) temiz gider. Bayrak kuyruğa yazıldıktan
  sonra kapatıldıysa posta temiz gider ve belirteç `flag_off` ile kapanır.
  `mail_queue.sent_at` relay'in postayı aldığı an.
- **Okuma:** `GET /v1/mail_tasks/summary` → `tracking_available` (gönderim
  formu kutuyu yalnız bu `true` iken gösterir) ve `tracking_always`
  (`SKYNOTIFY_TRACKING_OPERATOR=on` iken `true`: her gönderim takipli, form
  kutuyu hiç göstermez); aynı iki alan `GET /v1/mail_tasks/tracking-mode`'da
  yalnız `skynotify:access` ile okunur (bir ayardır, gönderim değil:
  `mails:read`'i olmayan, yalnız onaya sunan kişi de görür); gönderim
  satırları, Mail onayı isteği ve `POST /v1/mail_tasks/single` yanıtı
  `tracking` alanı taşır.
- **Hiç takip edilemeyen gönderim:** alıcısının kaydını tutmayan posta
  (`erase_after_send`, [hesap-silme-ve-tek-posta](hesap-silme-ve-tek-posta.md)).
  Satır posta gidince silinir, açılmanın yazılacağı bir kayıt kalmaz. Yanıt
  nedeni `tracking_skip_reason: "erase_after_send"` ile söyler:
  `POST /v1/mail_tasks/single` (öteki gönderimlerde alan yoktur),
  `GET /v1/mail_tasks`, `GET /v1/mail_tasks/{id}` ve
  `GET /v1/mail_tasks/{id}/tracking` (öteki gönderimlerde `null`). Bir
  alıcının `tracking_skip_reason`'ı ayrıdır: o, takipli bir gönderimde o
  kişinin neden takip edilmediğidir.
- **Hesap silme** kişiye giden satırların olaylarını siler, belirteçlerini
  siler (`tracking_token` NULL), kişiyi adlandıran (yazıldığı gibi ya da URL çözülmüş) ya da yalnız
  ona giden gönderimin bağlantılarının adresini boşaltır; sayaçlar
  `tracking_events_deleted`, `tracking_links_cleared`
  ([`docs/data-lifecycle.md`](data-lifecycle.md#open-and-click-tracking)).

### Sistem postaları (`SKYNOTIFY_TRACKING_SYSTEM`)

Takip bütün postalardadır; gizli anahtarlı
bağlantılar takibe girmez. **Varsayılan kapalı**; açılış, aydınlatma
metni bu kapsamla yayımlandıktan sonra. Yalnız
`SKYNOTIFY_TRACKING=on` iken etkilidir: `on` + `SKYNOTIFY_TRACKING=off` hata
değildir, hiçbir şey yapmaz, açılış satırı uyarır (takibi kapatmak SkyNotify'ın
açılmasını hiçbir zaman engellemez).

- **Hangi postalar:** servislerin istemeden gönderdiği postalar: bir servisin
  token'ıyla gelen `POST /v1/mail_tasks/single` (Keycloak'ın giriş/kayıt
  kodu, doğrulama, parola sıfırlama; core; Forms onayları), core'un
  bildirimleri (`POST /v1/notifications`, her iki şeritte) ve SkyNotify'ın
  kendi Mail onayı bildirimleri. Şablonun System ya da hassas olması takibi
  engellemez. Bir kişinin (operatörün) gönderimi bu bayrağa bağlı değildir:
  `SKYNOTIFY_TRACKING_OPERATOR` kapalıyken kutuyu işaretlemediyse takip
  edilmez, işaretlediyse yukarıdaki kuralla; açıkken her zaman (aşağıda,
  "Operatör postaları"). Forms kaynağı gönderimi (yanıtlayanlara operatör
  postası) de o bayrağa bağlıdır.
- **Şerit değişmez:** posta kendi şeridinde kalır (tekil posta ve sistem
  bildirimi sistem şeridinde, toplu bildirim toplu şeritte); gönderen
  şeridi (`LaneOf`) ve gönderim katmanı aynıdır, piksel ve tıklama adresi
  her yolda gönderim anında yerleştirilir.
- **Kim:** her alıcı yukarıdaki kuralla: `sub`'ı bilinen (bildirim) core'a
  sorulur; yalnız adresi bilinen (tekil posta, onay bildirimi) önce
  Keycloak'ta tam doğrulanmış birincil e-postayla aranır, hesap yoksa
  hesapsız takip edilir (ör. henüz doğrulanmamış kayıt adresi), varsa core
  karar verir. Keycloak ve core gönderimin veritabanı işlemi başlamadan önce,
  **ikisi birlikte en çok 2 saniye** sorulur (giriş kodunu bekleyen biri
  var); süre dolarsa ya da yanıt yoksa alıcı yine takip edilir, posta
  gider. Mail onayı bildirimlerinde bütün onaycılar tek seferde sorulur
  (Keycloak en çok 5 eşzamanlı, core bir kez), sonra her bildirim kuyruğa
  yazılır: işlem onaycı sayısından bağımsız en çok 2 saniye bekler.
- **Gizli bağlantı hiçbir zaman `/t/`'den geçmez:**
  - İçeriği hassas posta (`mail_task_content_sensitive()`: kod ya da tek
    kullanımlık bağlantı taşıyan posta; `keycloak.*`, `account.*`,
    `auth.*` ve kilitli anahtar sözcükleri, hassas işaretli şablon, içeriği
    hakkında bir şey söylemeyen tekil posta): **yalnız piksel**, hiçbir
    bağlantı yeniden yazılmaz, `mail_task_links`'e hiçbir şey yazılmaz.
    (Saklama işi de hassas gönderimin bağlantı adreslerini boşaltır.)
  - Öteki sistem postası: piksel, ve tıklama adresi **yalnız şablonun
    kendisinin olduğu gibi yazdığı** bağlantılarda: `href`'inde hiçbir
    şablon eylemi (`{{…}}`) olmayan, dolayısıyla her alıcının postasında
    aynı olan adres (`tracking.LiteralLinks`). Değişkenin doldurduğu ya da
    içine değişken giren her bağlantı (sıfırlama, doğrulama, giriş
    bağlantısı, `?davet=` gibi kişiye özel kod) olduğu gibi gider ve
    kaydedilmez; tek alıcılı gönderimin "değişkenli bağlantı da kaydedilir"
    istisnası burada yoktur. Serbest gövdeli şablonun (`safeHTML .BodyHtml`)
    gövdesindeki bağlantılar da değişkenden geldiği için yazılmaz.
  - `data-skynotify-notrack` ve öteki kurallar (`mailto:`, `unsubscribe`,
    `communication-preferences`, `/t/`) her postada geçerlidir.
  - Emsal: SendGrid parola sıfırlama gibi postalarda `clicktracking`'i
    kapatmayı, Postmark bağlantı başına `data-pm-no-track`'i önerir; burada
    varsayılan güvenli taraftır: emin olunamayan bağlantı takibe girmez.
- **Kayıt:** gönderim `tracking_requested = true` olur; tekil postanın
  `POST /v1/mail_tasks/single` yanıtı alıcı gerçekten takip ediliyorsa
  (belirteç aldıysa) `tracking: true`, core hayır dediği için edilmiyorsa
  `tracking: false` der. Satır nedenleri, raporlar, geri alma, hesap silme ve saklama aynıdır.
- **Kişi raporu:** sistemin gönderdiği postanın (sistem şeridinde,
  `mail_queue.priority > 0`, ve bir kişi göndermedi: servis tekil postası,
  SkyNotify'ın Mail onayı bildirimi) kişileri
  `GET /v1/mail_tasks/{id}/tracking/recipients`'te `skynotify:mails:read`
  ile okunur; `sent_by` bir kişiyi (bildirimi doğuran isteyen ya da karar
  veren) adlandırsa da o kişi rol olmadan okuyamaz: sistem postasının
  gönderen kişisi yoktur ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)). Kişinin kendi
  gönderimi hangi şeritte olursa olsun, `/v1`'e erişen gönderen onun kişi
  listesini rol olmadan da okur ("Kim okur"). İstisna: 2026-11-24'ten önce
  kuyruğa girmiş sistem şeridi tekil postasında gönderenin kişi mi servis mi
  olduğu yazılı değildir; o posta sistem postası sayılır ve kişi listesi yalnız
  `skynotify:mails:read` ile okunur.
- **Geri dönüş:** `SKYNOTIFY_TRACKING_SYSTEM=off` + yeniden dağıtım: yeni
  sistem postaları takipsiz. Bilinen sınır: kapatmadan önce kuyruğa girmiş
  (saniyeler içinde giden) sistem postası takipli gider, daha önce gitmiş
  sistem postalarının açılması `SKYNOTIFY_TRACKING=on` kaldıkça yazılmaya
  devam eder. **Tam geri dönüş için `SKYNOTIFY_TRACKING=off`:** kuyrukta
  bekleyen takipli satır da temiz gider (belirteci `flag_off` ile kapanır),
  yeni olay yazılmaz; silme için saklama işinin `purge` kipi (aşağıda).
  Eski imaja dönüş açılışı bozmaz: `SKYNOTIFY_TRACKING_SYSTEM` ve
  `SKYNOTIFY_TRACKING_OPERATOR` değerleri `off|on` dışına çıkmaz, eski imaj
  `SKYNOTIFY_TRACKING_OPERATOR`'ı hiç okumaz.

### Operatör postaları (`SKYNOTIFY_TRACKING_OPERATOR`)

Panelden giden postalarda takip **her zaman açık**;
gönderim formunda "takip et" kutusu ya da sorusu yok, gönderim başına
kapatılamaz. Sektörden bilinçli sapma: Mailchimp, HubSpot, Dynamics 365
Customer Insights ve SendGrid takibi varsayılan açık tutar ama kampanya ya
da gönderim başına kapatmaya izin verir; burada gönderim başına kapatma
yoktur. 2026-11-24'ten beri alıcı tarafında da kapatma yoktur (my.'daki itiraz
ayarı kalktı); kapatma yalnız işletmenin anahtarlarıyladır (bayraklar,
core'un `COMMUNICATION_TRACKING_MODE=opt_in` freni).
**Varsayılan kapalı**; açılış, aydınlatma metni bu kapsamla
yayımlandıktan sonra. Yalnız
`SKYNOTIFY_TRACKING=on` iken etkilidir; `on` + `SKYNOTIFY_TRACKING=off` hata
değildir, hiçbir şey yapmaz, açılış satırı uyarır.
`SKYNOTIFY_TRACKING_SYSTEM`'den bağımsızdır: biri açılıp öteki kapalı
kalabilir, ayrı ayrı geri alınır.

- **Hangi postalar:** bir kişinin token'ıyla kuyruğa giren her gönderim:
  `POST /v1/mail_tasks` (internal liste, Keycloak grubu),
  `POST /v1/mail_tasks/single` (gönderim formunun kişileri),
  `POST /v1/mail_tasks/form-source` (Forms yanıtlayanları) ve onaylanan
  Mail onayı isteği (liste, grup, kişiler, Forms kaynağı). İstekteki
  `tracking` alanı yok sayılır (`false` da); yanıt, gönderim satırı ve onay
  isteği `tracking: true` der (Forms kaynağının tekrarı, ilk gönderimin
  takibini). Onay isteği takipsiz gönderilmiş olsa da bayrak açıkken
  onaylanırsa takipli gider. Servislerin postaları ve SkyNotify'ın
  bildirimleri bu bayrağa değil `SKYNOTIFY_TRACKING_SYSTEM`'e bağlıdır.
- **Şablon fark etmez; hassas postada yalnız piksel:** System ya da hassas
  şablon da takip edilir; içeriği hassas gönderim (`mail_task_content_sensitive()`:
  hassas işaretli ya da kilitli anahtarlı şablon, kişiye giden gönderimde
  içeriği hakkında bir şey söylemeyen şablon) **yalnız piksel** alır.
- **Bağlantılar: bütün alıcılara aynı gidenler** (Mailchimp, HubSpot ve Dynamics kampanya gövdesindeki her bağlantıyı
  sayar, istisna işaretli bağlantıdır): öteki gönderimde tıklama adresi,
  her alıcının postasında aynı olan ve alıcıdan hiçbir şey almayan
  bağlantılara konur: şablonda düz yazılmış, ya da gönderimin kendi
  değişkeninden gelen (serbest gövdeli şablonun `safeHTML .BodyHtml`
  gövdesindeki bağlantılar, herkese bir kez yazılmış adres, `href`'te
  kısmen gönderim değişkeni). Alıcıdan gelen (`.Email`, `.FullName`,
  `.UnsubscribeUrl`, tamamen ya da kısmen) hiçbir bağlantı `/t/`'den
  geçmez, tek kişiye gönderimde de: #85'in "tek alıcılı gönderimde
  değişkenli bağlantı da kaydedilir" istisnası bu bayrak açıkken yoktur.
  Kural, postanın gönderimin değişkenleriyle iki uydurma alıcı için
  (`.invalid` ve `.example` alanlarında, RFC 2606) yeniden işlenmesiyle
  uygulanır: iki uydurma postada ve her gerçek postada aynı olan bağlantı
  alıcıya bağlı değildir. İki uydurma alıcının adı, adresi ve abonelik
  adresi uzunlukta, ilk ve son karakterde, adres yerel kısımda ve alanda
  da farklıdır; `{{len .Email}}` ya da `{{slice .Email 0 1}}` gibi bir
  türevden yapılan bağlantı da iki uydurma postada ayrışır, kaydedilmez. Uydurma posta işlenemezse yalnız
  şablonda düz yazılmış bağlantılar sayılır. Gövde değişkeni şablon olarak
  yorumlanmaz: gövdeye yazılan `{{.Email}}` metindir, alıcının adresine
  dönüşmez. Tek istisna alıcının adı etiketidir ("Serbest duyuruda alıcının
  adı"): yalnız metne girer, hiçbir bağlantının adresine girmez. `data-skynotify-notrack` öteki kurallarla her zaman geçerlidir;
  serbest gövdede de: temizleyici `<a>` üzerinde boş ya da `true` değerli
  `data-skynotify-notrack`'i geçirir (başka öznitelik geçmez), panel
  düzenleyicisindeki "Bu bağlantıyı sayma" anahtarı bunu yazar. Kişiye
  özel ya da tek kullanımlık bir bağlantı (kişisel davet, toplantı
  adresi) böylece `/t/`'den geçmez ve `mail_task_links`'e yazılmaz
  (SendGrid `clicktracking=off`, Postmark `data-pm-no-track`, Mandrill
  `mc:disable-tracking` gibi). Yalnız bağlantı başına; gönderimin tamamı
  için kapatma yoktur. Sistem postalarının kuralı değişmedi: orada yalnız şablonda
  düz yazılmış bağlantı sayılır, çünkü servisin değişkeni gizli anahtar
  taşıyabilir.
- **Kim:** her alıcı yukarıdaki kuralla: grup üyeleri `sub`'larıyla core'a
  sorulur; gönderim formunun kişileri, onay isteğinin kişileri ve Forms
  yanıtlayanları önce Keycloak'ta aranır (hassas şablonda da), hesap yoksa
  hesapsız takip edilir; internal listenin adres-yalnız alıcıları aranmaz,
  hesapsız takip edilir. Bütçeler kişi gönderimininkidir: bir gönderimin bütün
  adresleri tek seferde, en çok 5 eşzamanlı aramayla **toplam 5 sn**
  içinde, sonra core bir kez (5 sn). Forms kaynağında arama kaynağı
  kilitleyen işlemden önce yapılır (kaynak değişmez); süre içinde yanıt
  gelmeyen adres hesapsız takip edilir, gönderim beklemez. Aynı
  isteğin tekrarı kimseyi yeniden sormaz.
- **Şerit:** her operatör postası toplu şerittedir (gönderen şeridi
  `duyuru`); bayrak kapalıyken kutusuz giden tekil posta sistem şeridine
  (`bilgi`) giderdi. `SKYNOTIFY_MAIL_PURPOSE=on` iken `islem` amaçlı
  operatör gönderimi de takiplidir, toplu şeritte bekler ve `bilgi@`'dan
  çıkar (yukarıda "Gönderim amacı ve kategori").
- **Geri dönüş:** `SKYNOTIFY_TRACKING_OPERATOR=off` + yeniden dağıtım: form
  kutuyu yeniden gösterir, yeni gönderim yalnız isterse takip edilir.
  Bayrak açıkken gönderilmiş, henüz onaylanmamış onay isteği `tracking: true`
  taşır ve onaylanınca istemiş gibi gider (System/hassas şablonda yalnız pikselle;
  Forms kaynağı takipsiz).
  Kuyrukta bekleyen takipli satır için ve tam geri dönüş için yukarıdaki
  `SKYNOTIFY_TRACKING=off`.

### Piksel, tıklama ve raporlar

Kimliksiz uçların OpenAPI sözleşmesi: [tracking-public.openapi.yaml](tracking-public.openapi.yaml).
Yetkili okuma uçları ana `/docs` belgesindedir.

- `GET|HEAD /t/o/{rt}` daima aynı 43 bayt GIF ve önbelleksiz başlıkları
  döner; geçersiz, kapalı, silinmiş, eski ve DB hatası ayırt edilmez.
  `HEAD` açılma sınıflandırılır (`scanner_likely`); `HEAD` **tıklama** hiçbir
  olay yazmaz.
- `GET|HEAD /t/c/{rt}/{lt}` yalnız kayıtlı hedefe 302 döner. Alıcı belirteci
  geçersiz, kapalı veya başka gönderime ait olsa da bağlantı çalışır; olay
  yazılmaz. Geçersiz bağlantı 404, silinen hedef 410 “kaldırıldı”, bir yıllık
  hedef 410 “süresi doldu” olur. DB kesintisi 503 olur; yanıtlar `no-store`
  ve `Referrer-Policy: no-referrer` taşır. Bayrak kapalıyken de yönlendirme
  çalışır. İstekten hedefe hiçbir parça eklenmez.
- SQL, alıcı satırı kilidi altında tüm replikalar birlikte açılmayı 5
  dakikada 1/toplam 20; tıklamayı bağlantı başına dakikada 1/alıcı başına
  toplam 50 ile sınırlar. Teslim edilmemiş veya `sent_at + 90 gün` dolmuş
  satır olay alamaz; imha işinin çalışması beklenmez. Süreç başına kayıt
  kovası 50 olay denemesi/sn (patlama 50), en çok 8 eşzamanlı DB işlemi,
  işlem başına 500 ms bütçe ve 2048 girdilik/30 sn negatif önbellek vardır.
  Kova dolunca piksel ve kayıtlı yönlendirme yanıtı değişmez, olay atlanır.
- Sınıflandırıcı sürümü `1`: UA sınıfı ve teslim zamanı sezgileri
  `internal/tracking/classifier.go`'dadır. 5 sn içinde 3 farklı bağlantıya tıklamada aynı
  sürümdeki bütün patlama `scanner_likely` olur. IP hiç okunmaz; ham UA ve
  Referer saklanmaz. `/t/o` ve `/t/c` hata/bozuk yol dahil kendi yanıtını
  üretir: günlük yalnız uç adı, sonuç sınıfı ve süre taşır.
- **Kim okur ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)):**
  `skynotify:mails:read` her gönderimin sayılarını ve kişi bazında raporunu
  (alıcının adı, adresi, açma ve tıklaması) okur; sistem postası da dahil,
  gizlenen sayı yoktur. `skynotify:mails:read` olmayan gönderen (Mail onayı
  isteyeni, Forms yanıtlayanlarına gönderen) kendi gönderiminin yalnız kişi
  listesini (`GET /v1/mail_tasks/{id}/tracking/recipients`) okur; sayılar,
  kuyruk ve içerik yine `skynotify:mails:read` ister. Uç `/v1`'dedir:
  `skynotify:access` taşımayan ekip postası Leader'ı oraya erişemez, kendi
  gönderiminin kişilerini de göremez. Sistemin gönderdiği postanın gönderen
  kişisi yoktur. `skynotify:mails:tracking:read` ve
  `SKYNOTIFY_SENDER_SEES_RECIPIENTS` bu sürümle kalktı (ortamda kalan
  anahtar okunmaz). Kuyruk (`GET /{id}/queue`) ve içerik uçları
  `skynotify:mails:read` ister.
- `GET /v1/mail_tasks/{id}/tracking` (`skynotify:mails:read`) yanıtı
  `{tracking_available, tracking_requested, retained, withheld,
  recipients_readable, report}`; `recipients_readable` çağıranın kişi
  raporunu okuyup okuyamayacağını söyler (ekran kişileri yalnız o zaman
  ister). Raporda
  `tracked_recipients`, `untracked_by_reason`, `unique_opens`,
  `unique_likely_human_opens` (otomatik olmayan tıklamadan çıkarım dahil),
  `automated_only_recipients`, `unique_clickers`, `clicks_by_link`
  (`id`, `position`, `clicks`, `unique_clickers`, `label`, `label_source`,
  `role`; gönderimin her bağlantısı, ekran yalnız `content` olanı gösterir)
  ve `series` vardır.
  Seri noktaları UTC'de ilk 72 saat saatlik, sonra günlük; `at`, `interval`,
  `likely_human_opens`, `automated_opens`, `likely_human_clicks`,
  `automated_clicks` taşır. Boş kovalar yazılmaz. Kimlik yoktur.
  `clicks_by_link`'in her bağlantısı hedefini de taşır: `url` gönderildiği gibi tam adrestir; tek
  kullanımlık giriş/sıfırlama bağlantısı ya da kod taşıyan bağlantı da
  maskelenmez (`mails:read` sahibi postayı tam görür).
  Boşalmış bağlantıda `url: null` ve
  `url_cleared_reason` (`expired` 1 yıl, `erased` maske/hesap silme). Son postadan 90 gün sonra
`retained: true`:
  yalnız kişisiz toplam (10'dan az alıcılıda gönderimden 1 yıl sonra
  silinir), yoksa `report: null`; seri dönmez.
  Her gönderimin sayıları (sistem postası da) takipli alıcı sayısı ne
  olursa olsun `mails:read` sahibine görünür; `withheld` eski istemciler
  için kalır, hep `false`. `_sort=open_rate` de
  `mails:read` ile açıktır. `tracking.TotalsMinRecipients` (10) saklama
  kuralıdır ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md): 10'dan az takipli gönderimin
  kişisiz toplamı 1 yıl sonra silinir). Aynı sayı, haber sonuçlarında ve
  Leader'ın kendi ekip postasının sonucunda küçük grup sınırıdır (aşağıda).
- **Gönderimleri karşılaştırma:** `GET /v1/mail_tasks/report`
  (`skynotify:mails:read`) gönderim listesinin satırlarını aynı süzgeç
  (`from`, `to`, `kind`, `template_id`, `list_id`, `sent_by`, `source`, `q`, `status`)
  ve sırayla döner, her birinin toplamlarıyla; sayfa en çok 100 satır, toplam
  `X-Total-Count`'ta. Yalnız sayı döner; SkyNotify'ın artık bilmediği sayı `0`
  değil `null`'dır:

  | Alan | Anlamı | Ne zaman `null` |
  |---|---|---|
  | `recipients`, `sent` | bütün alıcılar; postası çıkanlar | — |
  | `pending` | postası henüz çıkmayanlar: kuyrukta bekleyenler ve o an gönderilenler | — |
  | `paused_at`, `paused_reason` | duraklatıldığı an ve nedeni (`operator` ya da `failure_rate`); bekleyenler sürdürülünce gider | duraklatılmamışsa |
  | `cancelled_at` | gönderimin iptal edildiği an; bekleyenler atlanır, çıkan postanın sayıları kalır | iptal edilmediyse |
  | `tracking_requested` | gönderim takipli mi kuyruğa alındı: `false` ise hiç izlenmedi, `true` iken `tracking` `null` ise toplam artık yok | — |
  | `delivered`, `undelivered` | postası çıkıp geri dönmeyenler; posta kesin ulaşmayanlar (gönderirken ya da sonradan reddedilen, gecikme hariç) | okuyucu kutulardan birini okumuyorsa, ilk posta kaydın başlangıcından önceyse ya da 1 yıldan eskiyse ([ayrıntı](geri-donen-posta.md)) |
  | `refused` | gönderirken kalıcı reddedilenler (`undelivered` içinde de); okuyucuya bağlı değil | ilk posta 21 Ekim 2026'dan önceyse ya da 1 yıldan eskiyse |
  | `tracking` | `tracked_recipients`, `unique_likely_human_opens`, `unique_clickers`; son postadan 90 gün sonra kişisiz toplamdan (`retained: true`) | gönderim takipsizse ya da toplam kalmadıysa |
  | `unsubscribed` | bu postadan sonra, başka bir duyuru postası almadan duyuru akışından çıkanlar | duyuru akışında olmayan gönderimde ve içerik silindikten sonra |

  `status` tek bir alıcı bile başarısız olunca, gerisi sürerken de `failed`
  der; yarıda iptal edilen gönderim `sent` ya da `failed` kalır. Oran bu yüzden
  yalnız `pending` 0 ve `cancelled_at` `null` iken hesaplanır.

  Çıkış bağlantısı gönderimi taşımaz, bu yüzden çıkış, adresin çıkmadan önce
  aldığı son duyuru postasına yazılır. Geri alınan çıkış sayılmaz.
- **CSV indirme:**

  | Uç | Satırlar | Rol |
  |---|---|---|
  | `GET /v1/mail_tasks/{id}/recipients.csv` | gönderimin bütün alıcıları; `status` (`queue` ucundaki gibi) ya da `filter` (`tracking/recipients` ucundaki gibi) verilirse yalnız onlar: ad, adres, teslim, açtı, tıkladı, not | `skynotify:mails:read` |
  | `GET /v1/mail_tasks.csv` | gönderim listesinin süzgecine uyan bütün gönderimler, yeniden eskiye, rapor toplamları ve bekleyen alıcı sayısıyla; durum listedeki gibidir, duraklatılıp bekleyeni kalan gönderimde "Duraklatıldı" (hata oranından kendiliğinden duraklayanda "Otomatik duraklatıldı"), yarıda iptalde "İptal edildi" | `skynotify:mails:read` |
  | `GET /v1/suppressions.csv` | engellenen adresler listesinin `reason` ve `q` süzgecine uyan bütün satırlar | listeyi okuyan roller |

  UTF-8 (BOM), noktalı virgül ve Türkçe başlık: Türkçe Excel doğrudan açar.
  Bilinmeyen değer boş hücredir (takipsiz posta, 90 günü geçmiş açılma). `=`,
  `+`, `-`, `@` ile başlayan hücre formül sayılmasın diye başına `'` alır.
  Tarih ya da sayı sanılacak metin de alır (`5.1.10` Türkçe Excel'de
  `05.01.2010` olurdu); toplamlar sayı, zamanlar tarih kalır.
  Dosya 500'er satır okunup gönderilir, bellekte bütünü tutulmaz; yarıda bir
  sayfa okunamazsa bağlantı kesilir, dosya tammış gibi bitmez. Her indirme
  dosyadan önce `csv_downloads`'a yazılır: kim, ne zaman, kaç satır, hangi
  gönderim, hangi süzgeç (arama metni ve gönderen yazılmaz, yalnız verildiği);
  kayıt yazılamazsa dosya verilmez. Kayıt
  `SENT_CONTENT_VIEWS_RETENTION_DAYS` saklanır. `GET /v1/csv_downloads` kayıtları
  yeniden eskiye listeler (`kind`, `task_id`, `from`, `to`, `_start`, `_end`;
  bir sayfa en çok 100 satır, uzun aralık 100'e kısalır); yalnız
  `skynotify:audit:read` okur, `skynotify:mails:read` yetmez.
  Bir kişi aynı anda bir dosya indirir, süreç aynı anda en çok iki dosya
  gönderir; aşılınca `429 csv.download_limit` ve `Retry-After`. 10 dakikada
  bitmeyen dosya kesilir. Adı alınamayan Keycloak grubu "Adı alınamadı" yazılır.
- **Onaylanan isteğin sonucu:**
  `GET /v1/mail_approvals/{id}` onaylanıp gönderilmiş istekte `result`
  döner; isteyen `skynotify:mails:read` olmadan da okur (erişim kuralı aynı:
  onaycı ya da isteğin sahibi). Yalnız toplamlar: `sent`, `skipped`
  (kuralla gönderilmeyen: bastırılmış ya da çıkmış adres, kapatılmış
  kategori, etkin olmayan hesap, ortak adres, ayrılmış alan adı, iptal),
  `failed`, `pending` (işlenen dahil), `undelivered` (kesin ulaşmayan;
  bilinmiyorsa `null`, `GET /mail_tasks/report` ile aynı kural), `returned`
  (postası çıkıp sonra geri dönen; `sent` ve `undelivered` içinde de); kişi kişi gönderimde bütün
  gönderimlerin tek toplamı, gönderim başına satır yok; ad ve adres yok.
  Takipli gönderimlerin `tracking` toplamı (`tracked_recipients`,
  `opened` = `unique_likely_human_opens`, `clicked` = `unique_clickers`)
  takipli alıcı sayısı ne olursa olsun görünür ve `tracking_withheld`
  `false`'tur. `skynotify:access` taşımayan Leader'da iki kural daha vardır:
  sonucu yalnız ekip postasında ve isteğin gittiği her ekibin hâlâ
  lideriyken görür (her okumada core'a sorulur; değilse ya da core cevap
  vermezse `result` yoktur), postası gerçekten çıkmış ve hâlâ takipte olan
  alıcı 10'dan azsa `tracking: null` ve `tracking_withheld: true` döner.
  Haber sonuçlarıyla aynı kişiler sayılır: postası çıkmayan, hesabı silinen ve
  takibi kapanan sayılmaz, `tracked_recipients` da ona bu sayıyı verir. 90
  günden sonra saklanan toplamın alıcı sayısına bakılır. Kutuya öğe
  yazılacak kişi 10'dan azsa `inbox.skipped` nedenleri `null` olur, yazılmayan
  kişi sayısı `reason_withheld`'dedir. Kaç kişiye gittiği gizlenmez. Bekleyen, geri gönderilmiş, reddedilmiş ve süresi
  dolmuş istekte `result` yoktur. Sonuç okunamazsa (2 sn bütçe, DB
  hatası) istek yine `200` döner ve günlüğe yazılır: teslim toplamları
  okunamadıysa `result` hiç yoktur, yalnız takip okunamadıysa `tracking:
  null`.
- `GET /v1/mail_tasks/{id}/tracking/recipients` `skynotify:mails:read`
  ister ya da `sent_by = token sub` (gönderimin kendi göndereni, kişi
  token'ı) yeter; ikisi de yoksa `403`. Servis token'ı ve sistem
  şeridindeki gönderim (servis tekil postası, Mail onayı bildirimi) yalnız
  rolle okunur ("Sistem postaları"). Takipli olsun olmasın gönderimin her
  alıcısını listeler (`tracked`, `tracking_skip_reason`). Parametreler
  `filter=opened|not_opened|clicked|automated_only`, `page` (1–1000000) ve
  `page_size` (1–100, varsayılan 25). Yanıt
  `{tracking_available, page, page_size, total, items}`; kişi satırı `id`,
  `recipient_sub`, `recipient_email`, `recipient_full_name`, `tracked`,
  `tracking_skip_reason`, `first_open_at`, `first_likely_human_open_at`,
  `likely_human_open_source` (`open|click_inferred|null`), `open_count`,
  `last_clicked_at`, `automated_only`, `source_classes`, `clicked_links`
  (`link_id`, `position`, `clicks`, `last_clicked_at`, `url`,
  `url_cleared_reason`, `label`, `label_source`, `role`; hedef tam adres,
  maskesiz) içerir. “opened” açılma veya
  otomatik olmayan tıklama çıkarımını, “not_opened” takip edilen postada
  ikisinin yokluğunu belirtir; “okumadı” anlamına gelmez. Token dönmez. Gönderimin
  son `sent_at`'ından (teslim yoksa `created_at`) 90 gün sonra 410 döner
  ("Kişi bazında takip kaydı 90 gün sonra silindi.");
  bu tarihten önce de her alıcının kendi 90 günlük pencere dışı olayları
  gizlenir. İki okuma ucunun bütçesi 2 sn, önbelleği `no-store`'dur.

### Geri alma: `PUT /v1/tracking-withdrawals/{sub}` (core'dan)

**Her posta takipli olduğundan beri (2026-11-24) bu uç bir sürüm boyunca yalnız uyumluluk için
durur:** kimlik ve `sub` denetimleri aynıdır, başarıda `204` döner, ama
hiçbir belirteç kapatılmaz, hiçbir olay silinmez (güncel core bu ucu artık
çağırmaz; eski core çağırırsa başarı alır ve kuyruğunu boşaltır). Günlük
satırı `"event":"tracking_withdrawal_ignored"`. Aşağıdaki "Etki" maddesi
2026-11-24 öncesini anlatır; sonraki sürümde uç kalkar.

Kişi my.'da takibi kapatınca (`enabled=false`) core bu ucu çağırırdı (tek
yön core → SkyNotify, postada kapatma bağlantısı yok). Hesap silme
ucunun kalıbı, **uygulama izni**: public `/v1` yolu (2026-12'ye kadar
`/internal/v1/tracking-withdrawals`, iç ağa sınırlıydı; eski yol kaldırıldı),
`skynotify:access` zincirinden önce kayıtlı; token realm'in JWKS'i ile yerelde
doğrulanır ve `azp` = `core` (core'un SkyNotify'ı zaten çağıran istemcisi),
`client_id` = `azp` (servis hesabı; kişi token'ı rolü taşısa da `403`),
`aud` ∋ `skynotify`, `resource_access.skynotify.roles` ∋
`skynotify:tracking:withdraw` ister. `core-erasure`'ın `skynotify:account:erase`
rolü bu uca **yetmez** (`403`). Çağıran istemci başına dakikada 120 istek;
fazlası `429 withdrawal_rate_limited` + `Retry-After`. Çağıranın kendi erişim
marker'ı her uçtaki gibi denetlenir.

```http
PUT {SKYNOTIFY_URL}/v1/tracking-withdrawals/7d3c1f6e-0b9a-4c55-9a51-3f4d2b8e6a10
Authorization: Bearer <core istemcisinin client credentials token'ı>
```

- Gövde yoktur (gönderilirse okunmaz). `{sub}` küçük harfli, tireli UUID;
  başka yazım ya da Silinmiş kullanıcı `400 invalid_withdrawal_subject`.
- Başarı **`204`**, gövdesiz; idempotent: tekrar çağrı da `204` döner,
  hiçbir şey değiştirmez. Bayrak açık ya da kapalı fark etmez.
- Etki (2026-11-24 öncesi; artık yapılmaz), tek işlemde: kişinin `recipient_sub`'ına giden bütün takipli
  satırlar `ORDER BY id FOR UPDATE` kilitlenir, açılma ve tıklama olayları
  silinir, sonra belirteçleri silinir (`tracking_token` NULL,
  `tracking_disabled_at` dolar; gönderilmiş ve kuyrukta bekleyen postalar
  dahil, bekleyen posta pikselsiz gider).
  Bağlantılara dokunulmaz: eski postaların bağlantıları yönlendirmeye devam
  eder. Daha önce yazılmış kişisiz toplamlar değişmez. Sonraki gönderimlerde
  core `tracking:resolve` ile `preference_off` der.
- Hatalar `application/problem+json`, sabit `code` ile: `401
  withdrawal_unauthorized`, `403 withdrawal_forbidden`, `503`
  (`token_keys_unavailable`, `access_gate_unavailable`; 2026-11-24 öncesi
  `withdrawal_store_unavailable` de) `Retry-After: 30` ile; core'un tekrar
  denemeli işi 5xx'te yeniden dener.
- Günlük yalnız `"event":"tracking_withdrawal_ignored"` satırı (2026-11-24 öncesi
  `"event":"tracking_withdrawal"` ve sayılar) ya da reddin sabit kodu; `sub` hiçbir
  yerde yazılmaz ya da yanıtta geri dönmez.
- Bilinen sınır: core'a gönderim kuyruğa yazılmadan hemen önce sorulur;
  geri alma o birkaç saniyelik aralığa denk gelirse o gönderimde kişi yine
  takipli kuyruğa girebilir (bir sonraki geri alma ya da hesap silme onu da
  kapatır).

### Saklama (`SKYNOTIFY_TRACKING_RETENTION`)

Saklama süreleri kararının ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)) imha işi kalıbı (core `RETENTION_SWEEP_MODE` ile aynı):
`off` (varsayılan, hiçbir şey koşmaz), `dry-run` (her kuralı çalıştırır,
işlemi geri alır: yalnız sayar), `apply` (değiştirir), `purge` (tam geri
dönüş, aşağıda). Açılışta `dry-run`; 1–2 dry-run makbuzu okunur okunmaz
`apply`'a alınır. 90 gün beklenmez: maskelenmiş ya da hassas gönderimin
bağlantı adresleri yalnız `apply`'da boşalır, ilk 90 gün apply yalnız bunu
yapar.

- **Zamanlama:** açılışta ve saatte bir "zamanı geldi mi" denetlenir; aynı
  kipte son 23 saatte `ok`/`partial`/`refused_large`/`would_refuse_large`
  biten bir koşu yoksa koşar. Bu denetim advisory lock alındıktan **sonra**
  yapılır: iki replika aynı gün iki kez koşmaz. Durum veritabanındaki
  makbuzlardan okunur: yeniden başlatma ya da yayın koşuyu tekrarlamaz; kip
  değişince yeni kip hemen koşar.
- **Tek koşu:** oturum advisory lock'u (`skynotify-backend tracking
  retention`); kilidi bulamayan replika hiçbir şey yapmaz, makbuz yazmaz.
- **Kurallar** (gönderim başına tek işlem; önce gönderimin takipli kuyruk
  satırları `ORDER BY id FOR UPDATE`, sonra bağlantılar, sonra olaylar;
  hesap silmenin kilit sırası):
  1. alıcılarından birinin postası 90 günden eskiyse ve henüz yoksa
     **önce** kişisiz toplam (`mail_task_tracking_totals`) gönderimin bütün
     olaylarından yazılır; her gönderimde, 10'dan az takipli
     alıcılıda yalnız gönderimin ilk yılında (geç koşu yazmaz).
     "Takipli alıcı" yalnız postası gitmiş (`status='sent'`) ve belirteci
     açık (geri almamış, silinmemiş) olandır; ötekiler toplamda
     `not_delivered` / `tracking_closed` nedeniyle görünür;
  2. postası 90 günden eski alıcıların belirteçleri silinir
     (`tracking_token` NULL, `tracking_disabled_at` dolar): eski adreslerdeki
     `rt` artık kimseyi göstermez, tıklama bağlantının kendi belirteciyle
     1 yıl yönlendirir;
  3. 1 yıllık bağlantıların adresi boşalır (`expired`); maskelenmiş ya da
     sonradan hassaslaşmış (`mail_task_content_sensitive()`) gönderimin
     bütün bağlantılarının adresi boşalır (`erased`);
  4. postası 90 günden eski alıcıların olayları silinir (geri dönüşsüz:
     açılma/tıklamayı kişiye bağlayan satır kalmaz);
  5. kuyrukta bekleyen ya da 90 gün içinde olan postası kalmayan gönderim
     kapanır (`tracking_closed_at`); raporu artık yalnız kişisiz toplamdır;
  6. 10'dan az takipli alıcılı gönderimin kişisiz toplamı, gönderimin
     oluşturulmasından 1 yıl sonra silinir (içerikle birlikte).
- **dry-run ile apply aynı tanımdan:** dry-run aynı ifadeleri çalıştırıp
  işlemi geri alır; apply önce dry-run'ı koşar, sonra değiştirir.
- **Fren:** bir koşuda kapanacak belirteç, silinecek olay ya da toplam veya
  boşalacak bağlantı sayısı `SKYNOTIFY_TRACKING_RETENTION_MAX_ROWS`'u (varsayılan 50.000)
  aşarsa apply hiçbir şey değiştirmez (`refused_large`, `error` düzeyinde
  `"alarm":"tracking_retention_brake"`). Karar yalnız apply'ın önce koştuğu
  dry-run sayılarına bakar; değişiklik yapan apply hiçbir zaman
  `refused_large` yazmaz. dry-run aynı durumu `would_refuse_large` diye
  raporlar. Biriken iş fren yüzünden her gün reddediliyorsa sınır bir
  yayınlık yükseltilir. `purge`'ün freni yoktur.
- **Makbuz:** her koşu `tracking_retention_runs`'a bir satır yazar (kip,
  başlangıç/bitiş, durum `ok|partial|refused_large|failed`,
  `events_cutoff`, durum ayrıca `would_refuse_large` olabilir; sayılar: `sends`, `totals_written`, `tokens_closed`,
  `totals_deleted`, `events_deleted`, `links_expired`, `links_erased`, `sends_closed`,
  `sends_failed`); kişi, belirteç ya da adres yoktur. Aynı sayılar
  `"event":"tracking_retention_run"` günlük satırındadır.
- **`purge` (tam geri dönüş):** `SKYNOTIFY_TRACKING=off` ister (yoksa açılış
  durur). Bütün belirteçleri siler ve bütün olayları siler, yaşına
  bakmadan; kişisiz toplamlar ve bağlantılar kalır, eski postaların
  bağlantıları yönlendirir. Her koşuda tekrarlanır (zararsız); iş bitince
  kip **`apply`'a** alınır (`off`'a değil: `off`'ta 1 yıllık bağlantı
  boşaltması, 10'dan az alıcılı toplamın 1 yıllık silinmesi ve hassas gönderimin bağlantı
  boşaltması da durur; bayrak kapalıyken `apply` zararsızdır). Elle SQL
  gerekmez.
- **Bilinen sınırlar:** (1) kişisiz toplam ilk alıcının 90 günü dolduğu
  koşuda bir kez yazılır; aynı gönderimin sonra giden alıcılarının o andan
  kendi 90 günlerine kadarki olayları toplama girmez (gönderim dakikalar içinde
  gittiği için pratikte etkisiz).
- **Geri dönüş (`20261023180000`, toplam her gönderimde):** imajı eskiye
  döndürmek yeterli, eski imaj yeni şemada çalışır (yalnız ≥10 toplam
  yazar). Down migration yalnız eski imaj ayaktayken ya da
  `SKYNOTIFY_TRACKING_RETENTION=off` iken koşulur: önce 10'dan az alıcılı
  toplamları siler (geri gelmez), sonra CHECK'i geri koyar; yeni imajın
  saklama işi arada 10'dan az bir toplam yazarsa CHECK düşer ve sürüm
  `dirty` kalır. Silinen belirteçler hiçbir geri dönüşte geri gelmez.

Makbuzlar (production sunucusunda, salt okunur):

```bash
docker service logs --raw --since 168h "$SERVIS" 2>&1 | grep -F '"event":"tracking_retention_run"'
```

### core sözleşmesi

SkyNotify, takip isteyen gönderimde `sub`'ı olan alıcılar için core'a bir kez
(1000'erlik partilerle) sorar:

```http
POST {CORE_URL}/v1/communication-preferences/tracking/resolve
Authorization: Bearer <skynotify-backend servis hesabının token'ı>
Content-Type: application/json

{"subs": ["7d3c1f6e-0b9a-4c55-9a51-3f4d2b8e6a10", "…"]}
```

```json
{"results": [
  {"sub": "7d3c1f6e-0b9a-4c55-9a51-3f4d2b8e6a10", "allowed": true, "reason": null},
  {"sub": "…", "allowed": false, "reason": "inactive"}
]}
```

- Her `sub` küçük harfli UUID, istekte bir kez, en çok 1000. Yanıt `200` ve
  sorulan her `sub`'ı **tam bir kez** içerir, başkasını içermez; değilse
  (ya da başka durum kodu, JSON dışı gövde) yanıt hiç yokmuş sayılır.
- `reason` yalnız `allowed: false` iken okunur: `inactive` (hesap etkin
  değil) ya da core'un freni `tracking_off` (`not_allowed` olarak
  kaydedilir). 2026-11-24 öncesi core `preference_off` (my.'da kapattı) ve
  `not_member` (`/UYELER` dışında) da derdi; SkyNotify onları da uygular.
  Bilinmeyen neden `not_allowed` olarak kaydedilir.
- Token: `KEYCLOAK_SERVICE_CLIENT_ID` (`skynotify-backend`) servis hesabının
  client credentials token'ı (Admin REST'in kullandığı); core `aud` ∋ `core`
  ve `core` istemcisinin `communication-preferences:read` rolünü
  (`resource_access.core.roles`) arar (core #256).
