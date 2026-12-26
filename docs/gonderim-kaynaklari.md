# Gönderim kaynakları: haber, ekip postası, Forms kaynağı ve alıcının adı

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Haberden gönderim (`POST /v1/news_sends`, `SKYNOTIFY_NEWS_SEND`)

Yayımlanmış bir News kaydını (inscribed `news`) bir kitleye postalar
([ADR 0067](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0067-news-and-announcements-are-mailed-through-skymail-and-core-picks-the-audience.md)). Varsayılan kapalı; kapalıyken uç
`503 news_send.not_enabled` döner.

| Değişken | Anlamı |
|---|---|
| `SKYNOTIFY_NEWS_SEND` | `off` (varsayılan) ya da `on`. `on` iken `SKYNOTIFY_NEWS_CMS_URL`, `CORE_URL`, `SKYNOTIFY_LIST_UNSUBSCRIBE=on` ve `SKYNOTIFY_MAIL_PURPOSE=on` zorunlu; biri eksikse açılış durur (haber postası tek tık çıkış başlığı ya da amacı, kategorisi ve beyanı olmadan gitmez) |
| `SKYNOTIFY_NEWS_CMS_URL` | inscribed'ın adresi, `/cms` yolu olmadan (`http://inscribed:8080` ya da `https://api.yildizskylab.com/api`) |
| `SKYNOTIFY_NEWS_IMAGE_HOSTS` | kapak görselinin gelebileceği hostlar, virgülle; her biri alt alan adlarını da kapsar. Varsayılan `yildizskylab.com`. Kapak yalnız `https` ve bu hostlardan gösterilir, öteki atlanır (üçüncü taraf görseli fiilen bir açılma pikseli olur) |
| `SKYNOTIFY_NEWS_READ_MORE` | "Devamını oku" nereye gider: `home` (varsayılan, sitenin ana sayfası; sitenin haber sayfaları gelene kadar) ya da `pages` (`/haberler/<slug>`, `/duyurular/<slug>`) |

- **Yetki.** Yalnız doğrudan gönderen gönderir: `skynotify:mails:write` ve
  `skynotify:mails:send` birlikte olan kişi (Keycloak ikisini yalnız ADMIN ve
  YK'ya eşler; [ADR 0067](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0067-news-and-announcements-are-mailed-through-skymail-and-core-picks-the-audience.md)). Servis hesabı `mails:send` taşısa da gönderemez.
  Eski `skynotify:announcements:send` Keycloak tohumundan çıktı ve
  hiçbir şey açmaz. Öteki kişilerin Mail onayına sunması sonraki dilimde.
- **Kayıt.** inscribed'dan anonim okunur (`GET /cms/collections/news/{slug}`).
  Bilinmeyen ya da arşivli kayıt `404 news_send.not_found`. Faz 1'de yalnız
  herkese açık kayıt postalanır; başka görünürlük `409 news_send.private_record`.
  Şema v2'nin alanları yoksa anlamları geçerli: `kind` yoksa `haber`,
  `audience` yoksa `herkes`; düz metin gövde paragraflara çevrilir.
- **Anlık görüntü.** Kayıt gönderimde olduğu gibi `mail_tasks.source_snapshot`'a
  yazılır, sürümüyle (`source_version`). Sonraki düzenleme web'i değiştirir,
  postayı ve raporu değiştirmez.
- **Kitle core'dan.** `POST /v1/audiences/resolve` (core `docs/news-audience.md`),
  SkyNotify'ın servis hesabıyla, 500'lük sayfalarla. core tercihi kapalı,
  devre dışı, doğrulanmamış ve adressiz hesabı dışarıda bırakır, kişiye
  kendi çıkış bağlantısını ve "neden aldın" metnini verir. Kitle üçtür:

  | `audience.type` | Kim | Kategori |
  |---|---|---|
  | `members` | kayıtlı herkes, aidat ödesin ödemesin; bir de içinde bulunulan yılın hesabını açmamış üyeleri | `club:<tür>` |
  | `year_members` | `season_id`'nin söylediği yılın aidatını ödemiş kişi, hesabını açmamış olsa da | `club:<tür>` |
  | `teams` | adı verilen ekipler, alt ekipleri ve takipçileri | `team:<id>:<tür>` |

  Bağlantısız kişi
  kuyruğa alınmaz (`skipped.no_unsubscribe_url`). core cevap vermezse hiçbir
  şey yazılmaz: `503 news_send.audience_unavailable`.
- **Yılın üyeleri (`year_members`).** Yılı core belirler. Canlı sayı
  `season_id` olmadan da sorulur ve o günün yılını döner
  (`counts.year.season_id`, `counts.year.label`); gönderim ve core'un onaylı
  gönderimi bu `season_id`'yi taşır (`400 news_send.year_invalid`). Gönderim
  anında o yıl geçerli değilse hiçbir şey yazılmaz: yıl tanımlı değilse
  `409 news_send.year_not_set`, başka yıl başlamışsa
  `409 news_send.year_changed`. core bu kitleyi tanımıyorsa ya da yıl üyeliği
  core'da kapalıysa `503 news_send.audience_unavailable`. Hiçbir durumda
  `members`'a ya da başka bir yıla dönülmez. Kitlenin adı yılı içerir
  (`source_audience = year_members:<season_id>`): gelecek yılın üyeleri başka
  kitledir, eksik kalanlara gönderim de ilk gönderimin yılını sorar.
- **Hesabını açmamış üye.** Aidatını ödeyip hesap açmamış kişi postayı kaydındaki
  adreste alır; gelen kutusu öğesi almaz. Sayısı `counts.without_account`'tadır:
  `total`'ın içinde, `members`'ın dışında. core onu `?withoutAccount=true`
  sorulunca `userId` ve `unsubscribeUrl` olmadan verir; çıkış bağlantısı
  SkyNotify'ın kendi adres bağlantısıdır, bağlantı kapalıysa ona gönderilmez
  (`skipped.no_unsubscribe_url`). Bu soruyu bilmeyen core onu vermez, sayısını
  `counts.skipped.no_account`'ta söyler. Posta giderken core'a yeniden sorulur:
  kaydı iptal edilmiş ya da yılı bitmişse posta gitmez; adresi bu arada bir
  hesabın olmuşsa o hesabın haberin türü için tercihi geçerlidir
  ([rıza kuralı](amac-riza-ve-cikis.md#tanıtım-postası-ve-hesapsız-liste-alıcısı-skynotify_promotional-skynotify_list_consent)).
  Sonradan hesap açan kişi, hesabının adresi başka olsa da, aldığı haberi ikinci
  kez almaz ve postadaki bağlantıdan kapattıysa yeni haber de almaz (gelen
  kutusuna da; `skipped.opted_out`). Bunun için her gönderimden önce hesapsız
  gidilmiş adreslerin şimdi kimin olduğu core'a sorulur
  (`recipients/resolve`); core cevap vermezse hiçbir şey yazılmaz. Hesapsız
  alıcıya giden [bildirim postaları](notifications.md) da bu adreslerdendir. Kapatmayı aynı
  bağlantının sayfası ya da panel kaldırır. Kişi hesabını açtıktan sonra Hesap
  Merkezi'nde bu türü kendisi açtıysa da yeni haber gider, yalnız açtığı tür
  ([son söz](amac-riza-ve-cikis.md#tek-tık-çıkış-ucu-skynotify_unsubscribe_link-mail_unsubscribes)).
- **Listede adı.** Gönderim listesi, ayrıntı, Özet, rapor ve CSV gönderimi
  kitlesinin adıyla verir, alıcı adıyla değil: `audience.name` "Kayıtlı herkes",
  "2026–2027 yılı üyeleri" ya da ekiplerin kodlarıdır; `kind` `mailing_list`,
  `mail_list_id` ve `source` boştur. Liste aynı adla da aranır (`q`); yıl kısa
  çizgiyle de yazılabilir (`2026-2027`).
- **Bir kez.** Bir kaydın postası bir posta kutusuna bir kez gider:
  `mail_queue.source_ref = news:<slug>` ve `(source_ref, lower(recipient_email))`
  kısmi tekil indeksi. Önce ekibe sonra bütün üyelere gönderilirse ekiptekiler
  `already_received` sayılır. Adresini sonradan değiştiren kişi de almış
  sayılır (`recipient_sub`), hesabını sonradan açan da; yalnız eski adresine ulaşmamış ve ulaşmayacak
  olan (kalıcı ret, eşleşmiş kalıcı geri dönüş, bastırılmış adres, tercih)
  yeni adresinde alır. Aynı kayıt aynı kitleye ikinci kez
  `409 news_send.already_sent` (`params.task_id`) döner; iptal edilmiş
  gönderim sayılmaz (iptal edilen alıcıya yeniden gönderilir, bkz.
  "Kısma ve görev düzeyinde işlemler"). Kuyruğa alırken
  başarısız yazılan satır (bastırılmış ya da çıkmış adres, render hatası)
  `source_ref` taşımaz.
- **Zamanlama.** `POST /v1/news_sends/scheduled` haberi ileri bir saate kurar:
  [zamanlanmis-gonderim.md](zamanlanmis-gonderim.md#haber).
- **Eksik kalanlara gönder.** `POST /v1/news_sends/{id}/resend-missing`
  (gövdesiz; doğrudan gönderen): bitmiş ya da iptal edilmiş gönderimin
  kitlesi core'dan yeniden sorulur, kaydın postasını hiç almamış olanlara
  (sonradan üye olan, adresi sonradan doğrulanan, satırı iptal edilen) gider.
  - İçerik ilk gönderimindir: aynı değişkenler, aynı `source_version` ve anlık
    görüntü. CMS'e sorulmaz; kaydın yeni sürümü gitmez. İçeriği saklama
    süresinden sonra boşalmış gönderim `409 news_send.content_cleared`.
  - Kimseye ikinci kez gitmez. Gitmiş, gitmiş olabilecek (`uncertain`) ve hata
    almış satırların kişileri `already_received` sayılır; geçici hatalar ilk
    gönderimde "başarısızları yeniden dene" ile döner. Tercih, çıkış ve
    bastırma yeniden okunur: arada çıkan kişiye posta gitmez.
  - Geçici hatayla kalan kişi, o satır artık yeniden denenemiyorsa eksik
    sayılır: gönderimi iptal edilmişse ya da kuyruğa alınalı (zamanlanmışsa
    başlayalı) 7 günü geçmişse. Satır kaydı bırakır (`source_ref` boşalır) ve
    bir daha kuyruğa dönmez, böylece ikinci posta doğmaz. Sunucunun yanıtı
    hiç gelmemiş satır (`send failed:`) bırakmaz: posta gitmiş olabilir. Elle
    yeniden denenmiş satır da, önceki hatası böyleyse, belirsizse ya da artık
    bilinmiyorsa bırakmaz.
  - Gönderimin gidecek satırı varken (sürüyor, duraklatılmış, iptali bitiyor)
    `409 news_send.still_sending`. Aynı kitleye süren bir ek gönderim varsa
    `409 news_send.resend_open` (`params.task_id` o ek). Aynı anda gelen
    isteklerden biri gönderir. Eksik yoksa ya da eksiklerin hiçbirine posta
    gidemiyorsa (hepsi bastırılmış ya da çıkmış; `params.failed` sayısı) ek
    yazılmaz: `422 news_send.no_recipients`.
  - Ek, kendi görevidir: `source_ref` aynı, `source_audience` ilk
    gönderiminki + `#ek-<n>`, `source_counts.resend_of` ilk gönderim. Ekten
    istenen ek de ilk gönderimi tamamlar.
- **Gönderimin kaynağı.** `GET /v1/mail_tasks` ve `GET /v1/mail_tasks/{id}`
  haber gönderiminde `source` taşır (`ref`, `slug`, `version`,
  `audience_type`, `teams`, `year`, `resend_of`). `source.current_version` kaydın
  şimdiki sürümüdür; yalnız tek gönderimde, CMS'ten en çok 2 saniyede okunur,
  okunamazsa `null` (görev yine 200); `source.changed` gönderimin sürümünden
  farklı olduğunu söyler. `source.current_state` nedenini söyler:
  `published` (yayında), `not_published` (CMS'te bu slug'la yayımlanmış kayıt
  yok: arşivlenmiş ya da silinmiş), `unavailable` (CMS yanıt vermedi). Üçünde
  de "Eksik kalanlara gönder" açıktır; panel `not_published` iken uyarır. `GET /v1/mail_tasks?source=news:<slug>`
  kaydın bütün gönderimlerini ve eklerini verir; CSV ve rapor ucu da alır.
- **Posta.** System template `club.news` (skynotify-frontend, Template seed);
  yoksa `409 news_send.template_missing`. Kanonik slug 200 karakteri aşarsa
  `400 news_send.slug_too_long`. Birden çok ekipli gönderimde görevin
  kategorisi core'un ilk `team:` kategorisidir (rapor sütunu); çıkış
  bağlantısı her kişide kendi kategorilerini kapatır. Toplu şerit, `duyuru` amacı ve
  core'un kategorisi (`SKYNOTIFY_MAIL_PURPOSE` açıkken), List-Unsubscribe
  satırın core bağlantısından (`SKYNOTIFY_LIST_UNSUBSCRIBE` açıkken). Gövde
  e-posta izin listesinden geçer; haber için `s`, `code`, `pre`, `hr` eklendi.
  Konu varsayılanı başlık, duyuruda başında "Duyuru: ".
- **Şablon değişkenleri.** Gönderimin: `Subject`, `Preheader`, `Title`,
  `Summary`, `BodyHtml` (`safeHTML` ile; yalnız `format=full`), `FullBody`,
  `HeroUrl`, `HeroAlt`, `CtaHref`, `CtaLabel`, `ReadMoreUrl`, `KindLabel`.
  Alıcının (core'dan): `AudienceReason`, `CategoryLabel`, `UnsubscribeUrl`.
- **Bağlantı etiketleri.** "Sitede oku", düğme ve gövdedeki bağlantılardan
  kendi adreslerimize (`yildizskylab.com`, alt alanları, `skyl.app`)
  `utm_source=email`, `utm_medium=email` ve `utm_campaign=<slug>` eklenir.
  Adreste `utm_source` ya da `utm_medium` varsa bağlantıya dokunulmaz; yalnız
  `utm_campaign` varsa o kalır, öteki ikisi eklenir. Kanal ekli kısa bağlantı
  (`skyl.app/<ad>/ig`) kaynağını kendisi söyler, ona da dokunulmaz.
  Başka sitelere, `mailto:`'ya, tercihler sayfasına, çıkış bağlantısına,
  API (`api.`, `…-api.`, `/api/`), dosya (`cdn.`, `media.`, uzantılı yol) ve
  giriş (`e.`, `kc-admin.`)
  adreslerine, imza ya da `token` taşıyan sorguya eklenmez. Etiket
  değişkenler hazırlanırken eklenir: önizleme, deneme ve gönderim aynı adresi
  taşır. Saklanan kayıt (`source_snapshot`) ve kutudaki bağlantı etiketsizdir.
  Daha önce hazırlanmış gönderim ve onun eki hazırlandığı adresle gider.
- **Rıza ve çıkış.** Alıcıların hepsi hesaptır (`recipient_sub`), bu yüzden
  `SKYNOTIFY_LIST_CONSENT`'in hesapsız adres kuralı bu gönderime uygulanmaz.
  SkyNotify'ın çıkış kaydı (`mail_unsubscribes`) kuyruğa alırken uygulanır.
- **Günlük.** Yalnız sayılar (`news_send_queued`): kişi, adres, bağlantı ve
  kaydın metni yazılmaz.
- **Önizleme, deneme, canlı sayı.** `skynotify:mails:write` ile:
  - `POST /v1/news_sends/preview`: gönderimin kuyruğa alacağı konu, HTML ve
    düz metin, çağıran okur olarak (örnek çıkış bağlantısı: tercihler sayfası;
    "neden aldın" core'un biçiminde örnek). Hiçbir şey yazılmaz.
  - `POST /v1/news_sends/test`: postayı yalnız çağıranın token'daki doğrulanmış
    adresine gönderir; konu "[Deneme]" ile başlar, kaynağı yoktur ("bir kez"e
    ve rapora girmez). Örnek çıkış bağlantısı yalnız gövdededir, List-Unsubscribe
    başlığı yoktur. Kişi başına dakikada en çok 3 (`429`); test postasının
    saatlik sınırına da sayılır, onun gibi kaydedilir ve gönderim listesinde
    görünmez ([`test-postasi.md`](test-postasi.md)).
  - `POST /v1/news_sends/count`: core'un yalnız sayıları (`countOnly`, adres
    okunmaz): üyeler, takipçiler, atlananlar; `already_received` kaydın bugüne
    dek ulaştığı posta kutusu sayısı (bu kitleden atlanacakların üst sınırı;
    kesin sayı gönderimde); bu kitleye gönderim varsa `already_sent_task_id`.
  - `GET /v1/news_sends/availability`: `SKYNOTIFY_NEWS_SEND` açık mı.
- **Kutu.** `MANUAL_INBOX_CHANNEL` açıkken `channels` ile kaydın başlığı,
  özeti ve bağlantısı kişinin uygulama içi kutusuna da, ya da yalnız oraya
  yazılır; bir kayıttan bir kişiye bir öğe
  ([`inbox.md`](inbox.md#elle-gönderim-manual_inbox_channel)).

### core'da onaylanan haber (`POST /v1/news_sends/approved`)

Panelde onaylanan haberin postasını core'un servis hesabı gönderir. Mail
onayına girmez, çünkü onay core'da oldu. Kişinin doğrudan gönderimi
(`POST /v1/news_sends`) değişmez; iki yol aynı anahtarı (`SKYNOTIFY_NEWS_SEND`),
aynı kitleyi, şablonu ve "bir kez" kuralını kullanır.

- **Yetki.** `skynotify:news:send` rolü ve core'un kendi servis hesabı
  (`client_id` = `azp` = `core`). Rolü taşısa da kişinin token'ı
  (`auth.service_account_required`) ve başka servis hesabı 403 alır. Ayrı rol,
  çünkü `skynotify:mails:write` kişilerde de vardır ve ucu tek başına core'a
  daraltmaz. Rol Keycloak'ta core'a verilene kadar uç kimseye açık değildir.
- **İstek.** `POST /v1/news_sends`'in alanları ve: `expected_version` (core'un
  inscribed'a yayımladığı sürüm), `approved_in` (`core`), `approved_by`,
  `requested_by` (Keycloak `sub`'ları; sunanın hesabı yoksa `null`),
  `self_approved`. Kategori istekte yoktur, core'un kitle cevabından gelir.
  Yalnız posta gider: `inbox` isteyen istek `400 send.inbox_not_supported`.
- **Tekrar anahtarı.** `Idempotency-Key` başlığı zorunlu
  (`400 news_send.idempotency_key_required`) ve gönderim durdukça saklanır.
  Aynı anahtar ilk cevabı döner (`Idempotent-Replayed: true`), kayıt sonradan
  arşivlenmiş olsa da; başka istekle `422 news_send.idempotency_key_reused`.
  `expected_version`, `approved_by` ve `requested_by` karşılaştırılmaz: hesabı
  silinen kişi yeniden denemeyi bozmaz.
- **Sürüm.** Okunan kayıt beklenenden eskiyse 1 ve 2 saniye sonra yeniden
  okunur; hâlâ eskiyse `503 news_send.record_behind` (`Retry-After: 30`).
  Daha yeniyse o sürüm gider: `source.version` giden, `expected_version`
  beklenen sürümdür. Arşivli ya da bilinmeyen kayıt
  `409 news_send.not_published`.
- **"Devamını oku"** `SKYNOTIFY_NEWS_READ_MORE=pages` iken kaydın
  `canonicalUrl`'una gider (yalnız `https`; yoksa sitedeki sayfasına). `home`
  iken sitede haber sayfası yoktur: `summary` isteği tam metin gider,
  bağlantı ana sayfadır. Cevaptaki `format` giden biçimdir.
- **Zamanlanmış gönderim.** Kayıt aynı kitleye SkyNotify'da zamanlanmış ve henüz
  gitmemişse yeni gönderim açılmaz; bekleyen, onaylanan sürüme geçer ve saati
  korunur ([zamanlanmis-gonderim.md](zamanlanmis-gonderim.md#haber)). Cevap `201`,
  `status: "scheduled"`, `queued: 0`. Tam o an gidiyorsa
  `503 news_send.schedule_firing` (`params.task_id`, `Retry-After: 30`).
- **Yeniden deneme.** `503` ve `409 news_send.cancel_finishing` aynı anahtarla
  yeniden denenir; öteki 4xx cevaplar kesindir. `409 news_send.already_sent`
  bu kitleye daha önce giden gönderimin kimliğini verir (`params.task_id`).
- **Kayıt.** Onaylayan, sunan, anahtar ve cevap `news_send_approvals`'ta, görevle
  aynı işlemde yazılır.

**Sonuç: `GET /v1/news_sends/{id}`.** Haber gönderiminin durumu, sayıları,
kaydı ve (core'dan geldiyse) onayı; alıcı, adres ve içerik yoktur.
`skynotify:mails:read` her haber gönderimini okur. core'un servis hesabı
`skynotify:news:send` ile yalnız kendi gönderimlerini ve onayladığı sürümle giden
zamanlanmış gönderimi okur, ötekiler 404'tür:
`mails:read` ona herkesin adresini ve postasını da açardı.

Zamanlanmış gönderimde iki alan daha vardır, ötekilerde boştur:

| Alan | Ne zaman dolu | Değer |
|---|---|---|
| `scheduled_at` | `status` `scheduled` | gidiş saati |
| `fire_error` | `status` `fire_failed` | neden gidemediği: [`schedule.error` kodları](zamanlanmis-gonderim.md) |

Yeniden denenen gönderimde `fire_error` boştur; yalnız vazgeçilince dolar.

Duraklatılan ya da iptal edilen gönderimi `stopped` söyler; okuyan önce
`stopped`'a, sonra `status`'a bakar. Duraklatılan gönderimin `status`'u
`sending`'dir, gitmeyen adres varsa `failed`: hata oranından kendiliğinden
duraklayan gönderim `failed` ve `stopped: paused` döner.

| `stopped` | Ne oldu | `remaining` |
|---|---|---|
| `paused` | duraklatıldı, sürdürülünce devam eder | bekleyen kişi (gönderilmekte olan dahil) |
| `cancelled_partway` | başladıktan sonra iptal edildi | iptal yüzünden gitmeyen kişi; iptalde bekleyen kalmamışsa `0` |
| `cancelled_before_time` | saatinden önce iptal edildi | boş: kitle hiç okunmadı |

Öteki gönderimlerde ve bekleyeni kalmamış duraklatılmış gönderimde ikisi de
boştur. `cancelled_partway` sayısı, gönderilmekte olan alıcı
(`recipient_counts.processing`) bitene kadar artabilir. Eksik kalanlara sonradan
gönderilmesi onu düşürmez.

**Haberin toplamı: `GET /v1/news_sends?slug=<slug>`.** Haberin bütün
gönderimleri tek toplamda: core'dan onaylananlar, elle yapılanlar ve eksik
kalanlara gidenler. Bir haber bir adrese bir kez gittiği için kimse iki kez
sayılmaz. Kişi, adres, içerik ve bağlantı yoktur; core'un servis hesabı bu
yüzden elle yapılan gönderimlerin toplamını da okur. Bilinmeyen slug sıfır
döner.

- `null` bilinmiyor, `0` gerçekten sıfır demektir.
- `tracked`, `openers`, `clickers` yalnız postası çıkan ve hâlâ takip edilen
  alıcıları sayar. Otomatik görünen açılma ve tıklama (güvenlik tarayıcıları)
  sayılmaz; gönderim sayfasındaki `unique_clickers` onları da sayar.
- Olaylar postadan 90 gün sonra silinmeye başlar. Haberin takipli ilk postası
  90 günü doldurunca üç sayı birden `null` olur (`tracking_open_until`);
  saklamak isteyen, sayıyı ondan önce okur. Posta takip kapalıyken çıktıysa ya
  da takip verisi `purge` ile silindiyse de `null`'dur. `tracked: 0`: takipli
  posta çıktı, alıcıların hepsi hesabını sildi.
- `settled: false`: bekleyen ya da gönderilmekte olan posta, duraklatılmış
  gönderim ya da saati bekleyen gönderim var.

**Kapalı adres: `POST /v1/news_sends/address-closure`.** core, Hesap Merkezi'nin
iletişim tercihleri ekranını hazırlarken kişinin kendi doğrulanmış adreslerini
gövdede verir (`email`: postanın gittiği adres, `other_emails`: ötekiler, en çok
5) ve duyuruların bu kişiye ne zaman kapandığını alır (`closed_at`; açıksa
`null`). Cevap bu adreslerin çıkış kayıtlarının en yenisidir: kişi hangi
adresinden, hangi postanın bağlantısından çıktıysa çıksın, hesabı o sırada
olsun olmasın. Kişi bir türü bundan sonra kendisi açtıysa o türün postası gider
([son söz](amac-riza-ve-cikis.md#tek-tık-çıkış-ucu-skynotify_unsubscribe_link-mail_unsubscribes)),
o yüzden anahtar ancak öyleyken açık görünür.

- Yalnız `core` servis hesabı, `skynotify:news:send` ile. Kişi soramaz; core
  yalnız soran kişinin kendi adreslerini gönderir.
- Geri dönen posta engeli burada yoktur: kişinin seçimi değildir, anahtarı
  açmak da kaldırmaz. Kişi onu `GET /v1/me/email-delivery` ile görür.
- Hiçbir şey yazmaz, günlüğe adres düşmez.

## Ekip postası (`SKYNOTIFY_TEAM_SEND`, `GET /v1/me/team_audiences`)

Leader kendi ekibine ya da altındaki alt ekiplere Mail onayıyla posta
gönderir ([ADR 0067](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0067-news-and-announcements-are-mailed-through-skymail-and-core-picks-the-audience.md)).
`TEAM_DELEGATION`'a bağlı değildir; SkyNotify'ın kendi anahtarıyla açılır.

| Değişken | Değer |
|---|---|
| `SKYNOTIFY_TEAM_SEND` | `off` (varsayılan) ya da `on`. `on` için `CORE_URL`, `SKYNOTIFY_MAIL_PURPOSE=on` ve `SKYNOTIFY_BULK_PREFERENCE=on` gerekir; eksikse açılış durur |

**Liderliği core söyler.** SkyNotify, core'un
`GET /v1/users/{sub}/teams` ucunu kendi servis hesabıyla
(`audience:read`) çağırır ve yalnız `role: leader` satırlarını kullanır.
Keycloak'tan ya da token'dan kendisi okumaz; core cevap vermezse ekip postası
yoktur (`503 team_mail.leadership_unavailable`, `Retry-After: 30`), SkyNotify'ın
geri kalanı etkilenmez. Rota kapısı core'un cevabını 60 sn tutar; gönderme,
yeniden gönderme ve onay her seferinde core'a yeniden sorar.

**Rolsüz Leader zinciri.** Şu rotalar `/v1`'in `skynotify:access` kapısından
önce kendi zincirindedir (token, hesap erişim kapısı, sonra `skynotify:access`
YA DA core'da en az bir `leader` satırı):

- `GET /v1/me/team_audiences`
- `POST /v1/mail_approvals`, `GET /v1/mail_approvals`, `GET /v1/mail_approvals/{id}`
- `POST /v1/mail_approvals/{id}/resubmit`, `/accept`, `/decline`, `/withdraw`, `/cancel`
- `GET /v1/templates/by-key/free.basic` (serbest duyuru çerçevesi; formun önizlemesi). `skynotify:templates:read` olmadan da okunur: rolsüz Leader ya da core'un lider dediği `skynotify:access` sahibi; başka anahtar bu rolü ister

`skynotify:access` taşıyan için bu rotalar `/v1`'dekiyle aynıdır ve core'a hiç
sorulmaz. `skynotify:access` taşımayan token'ın öteki SkyNotify rolleri (örneğin
onaycı rolü) bu zincirde yok sayılır. Rolü olmayan kişinin token'ı kişinin kendi token'ı olmalı ve `aud`'u
SkyNotify'ı adlandırmalıdır (yoksa 401; servis hesabı 403
`auth.person_required`). Rolsüz Leader yalnız ekip postası gönderir, yalnız
serbest duyuru çerçevesiyle (`free.basic`, `403
team_mail.free_announcement_only`), yalnız kendi isteklerini görür; başka
hiçbir SkyNotify ucuna giremez. Onaylanan isteğinin sonucunu
`GET /v1/mail_approvals/{id}` yanıtındaki `result` toplamlarından, ekiplerin
lideri olduğu sürece okur ("Piksel, tıklama ve raporlar").

**Kişinin ekipleri.** `GET /v1/me/team_audiences` lider olduğu ekipleri yol
sırasında verir: `id`, `path`, `code`, `display_name`, ağaç (`parent_id`,
`depth`), sabit kategori (`team:<id>:duyuru`) ve alıcı sayısı (ekibin ve alt
ekiplerinin hesabı açık, e-postası doğrulanmış üyeleri, Leader grupları dahil,
kişi başı bir; adres ve ad yok; atlananlar `group_skipped`'te,
[gonderim-motoru.md](gonderim-motoru.md#grubun-atlanan-üyeleri)). Anahtar kapalıyken `404 team_mail.off`.

**Onay isteği.** `team_ids` (1..50) `mail_list_id`, `recipients` ve
`form_source_id` yerine seçilir; `skynotify:lists:read` gerekmez. Her ekip
kişinin lider olduğu ekiplerden olmalıdır (`403 team_mail.not_leader`); Leader
grubu ve Privileged kök hiçbir zaman seçilemez. Üst ekiple alt ekibi birlikte
seçilirse alt ekip düşer; kalanlar yol sırasında saklanır (`mail_approvals.team_ids`,
ilki aynı zamanda `mail_list_id`). Amaç her zaman `duyuru`'dur, kategori
ekibindir; gövde başka amaç ya da kategori söyleyemez (`400
team_mail.purpose_fixed`), tanıtım olamaz. Ekip postasında serbest duyuru
(`free.basic`) `skynotify:templates:read` istemez, gönderen kim olursa olsun;
başka şablon bu rolü ister. Rolsüz Leader eski, ekip postası olmayan
isteğini kabul edip gönderemez.

**Onay anında** liderlik yeniden sorulur. Liderliği biten ekip düşer, bir
`edited` olayıyla (gerekçe ve `audience` değişikliği) kaydedilir, ötekiler
gider; Keycloak'tan silinmiş ekip de aynı biçimde gerekçesiyle düşer; hiçbiri kalmazsa istek gerekçeyle reddedilir (`409
mail_approval.team_leadership_lost`). core cevap vermezse istek beklemede
kalır (`503`), onaycı sonra yeniden dener. Her ekip kendi kategorisiyle ayrı
gönderimdir. Alıcı başına tek posta: iki seçili ekipte olan kişi postayı yol
sırasında ilk gelen ve kategorisini kapatmadığı ekibin gönderiminden alır;
ikisini de kapattıysa ilk ekibin gönderiminde atlandı yazılır. Tekilleştirme
kuyruğa alma anında yapılır; sonradan bir ekibin kategorisini kapatan kişiye
öteki ekibin postası gitmez (bilinen boşluk). Takip ekranı bu sürümde
değişmedi.

### Ekip postasında geri dönüş

Sıra önemlidir; imajı önce geri almayın.

1. **Anahtarı kapatın:** `SKYNOTIFY_TEAM_SEND=off` ve yeniden dağıtım. Yeni ekip
   isteği açılamaz, rolsüz liderin zinciri kalkar, bekleyen ekip isteğinin
   onayı `409 mail_approval.team_mail_off` alır ve gönderilmez.
2. **Bekleyen ve geri gönderilmiş ekip isteklerini kapatın:** onaycı her
   birini gerekçeyle reddeder ya da 7 günlük süre dolana dek beklenir.
   Hangileri olduğunu `team_ids IS NOT NULL AND state IN ('pending',
   'returned')` söyler.
3. **Ancak sonra imajı geri alın.** Eski imaj `team_ids`'i bilmez: açık bir
   ekip isteğini yalnız ilk ekibe (`mail_list_id`) giden bir grup gönderimi
   sanar ve onaylanırsa öyle gönderir. Göçü geri almak (`down`) gerekmez;
   sütun eski imajı etkilemez.

## Forms kaynaklı alıcı snapshotı

Forms'un mevcut alıcı aktarımı ve manuel/liste/Keycloak gönderimleri korunur.
Yeni kaynak akışı `POST /v1/form_mail_sources` ile Forms backend'in yetkiyle
hazırladığı alıcıları bir kez kaydeder; tarayıcı alıcıları veya form başlığını
bildirmez. `GET /v1/form_mail_sources/{id}` yalnız sahibine, `no-store` ile
kaynak bilgisini verir. Hazırlanan kaynak 30 dakika içinde sahibince
`POST /v1/mail_tasks/form-source` ile doğrudan gönderilir veya mevcut
`POST /v1/mail_approvals` isteğindeki `form_source_id` ile onaya sunulur.
Kutu kanalı açıksa ikisi de `channels` ve `inbox` alır
([inbox.md](inbox.md#elle-gönderim-manual_inbox_channel)).
Doğrudan gönderim, liste gibi, `skynotify:mails:write` ister; tekil postalar
için olan `skynotify:mails:send` yetmez (403), o rolü tutan kaynağı onaya sunar.
Onay mevcut şablon okuma ve onay rollerini kullanır.

Yeni kaynak hazırlama şu iki zorunlu değer yokken kapalıdır (503); eski yollar ve
geçmiş gönderimler etkilenmez:

- `SKYNOTIFY_FORMS_SOURCE_SERVICE_SUB`: Forms'un gerçek servis hesabının tam UUID'si.
- `SKYNOTIFY_FORMS_SOURCE_MAX_RECIPIENTS`: yalnız bu özellik için pozitif, dağıtımda
  seçilen üst sınır; varsayılan ürün limiti yoktur. Mevcut HTTP body limiti ayrıca
  geçerlidir. Fazlası kesilmez, istek reddedilir. Manuel alıcı sınırı 100 kalır.
- `SKYNOTIFY_FORMS_SOURCE_CLIENT_ID`: mevcut Forms servis istemcisi; varsayılan `forms`.

Yalnız yeni hazırlama ucunda, aynı bearer yerelde doğrulandıktan
sonra tam servis sub'ı, issuer, SkyNotify audience'ı ve eşit
`azp`/`client_id` doğrulanır. Genel token audience modu değişmez. Canlı servis
kimliği ve limit dağıtım öncesi doğrulanmadan özellik açılmaz; token veya servis
kimlik bilgisi çıktıya yazılmaz.

Kaynak immutable snapshot'tır: onay yeni form yanıtı çekmez. Bir kaynak tek
onay/gönderime atomik bağlanır; aynı isteğin tekrarı aynı kaydı döndürür.
Alıcı yenilemek yeni kaynak ve yeni onay ister. Onay bir kez, tek bulk task ve
alıcı başına mevcut queue satırıyla gönderilir. Yeni kaynak, ilk sürümde mevcut
adres bilgisini kullanır; kişi izleme kapsamını genişletmez. Gönderim/onay
readback'inde `audience.kind=form`, `source=forms`, form/source kimliği, ad,
hazırlanma zamanı ve alıcı sayısı yer alır; eski audience alanları korunur.

Kaynak bilgisi (`POST` yanıtı ve `GET`) `unnamed_count` ile adı boş
yanıtlayan sayısını da verir: alıcının adını kullanan duyuruda ("Serbest
duyuruda alıcının adı") gönderim sayfası bunu uyarı olarak gösterir.

Hesap silme kaynak sahibini ve eşleşen alıcı/başlık bilgisini de temizler.
Etkilenmiş snapshot geçersizleşir; bekleyen kaynakla gönderim/onay 409 verir.
Harcanmamış süresi dolan kaynak mevcut expiry döngüsünde temizlenir. Kaynak
verisi varken migration down veri silerek geri dönmez; uyumlu binary kullanılır.

## Serbest duyuruda alıcının adı

Gönderimin kendi değişkenleri veridir, şablon değildir: serbest duyurunun
gövdesine yazılan `{{.Email}}` metin olarak gider. Bunun tek istisnası
alıcının adıdır (sektörün "merge tag"i: Mailchimp `*|FNAME|*`, SendGrid
`{{first_name}}`). Tam
olarak iki etiket, yazıldığı gibi tanınır (`internal/mailer/recipient_name.go`):

- `{{.FullName}}`: alıcının adı;
- `{{or .FullName "katılımcı"}}`: ad, ya da adı boş alıcıda tırnak içindeki
  yedek (1–60 karakter; `"` `\` `{` `}` `<` `>` `&` ve denetim karakteri
  yok). Yedeksiz etiket adı boş alıcıda hiçbir şey basmaz. Mailchimp,
  HubSpot, Braze ve Klaviyo'nun "varsayılan değer"i budur.

Başka her `{{…}}` (başka değişken, `range`/`if`/işlev, boşluklu ya da
kırpma işaretli etiket) bugünkü gibi metin kalır; hiçbir şablon motoru
çalışmaz, etiket metin olarak bulunup değiştirilir. Etiketlerin anlamı Go'nun
aynı ifadeye verdiği anlamla aynıdır.

- **Nerede:** şablonun konusunun bastığı gönderim değişkenlerinde (free.basic:
  `Subject`; ön başlık da onu basar) ve `safeHTML` ile basılanlarda
  (free.basic: `BodyHtml`). Gövdede yalnız metinde, ad HTML kaçışlı;
  öznitelikte, dolayısıyla bağlantı adresinde asla. Yalnız `safeHTML` ile
  markup basan şablonlarda (free.basic, Haber); markup basmayan şablonda
  (servis postaları: konuları form başlığı ya da yanıtlayanın yazdığını
  basabilir) hiçbir değişken dolmaz. Alıcının kendi değişkenleri (Haber
  gönderiminin `AudienceReason`'ı gibi), şablonun kendi metni ve öteki
  değişkenler değişmez.
- **Ad:** satırın `recipient_full_name`'i; boşluk ve denetim karakteri
  dizileri tek boşluk, baş ve sonu kırpılmış. İlk ad türetilmez: satırda
  yalnız tam ad var; iki göbek adlı Türkçe adın hangisinin ilk ad olduğu
  tahmin edilmez.
- **Takip:** bağlantılar herkese aynı kalır (`linksSendLevel`'in iki uydurma
  alıcısı da farklı ad alır, bağlantı ortak kalır); ad yalnız metindedir.
- **Saklama:** ad, gönderilen içerikte postanın kendisi gibi durur
  (`recipient_full_name` zaten satırdadır); Account erasure içeriği her
  zamanki gibi boşaltır.
- **Önizleme:** skynotify-frontend aynı iki etiketi aynı kuralla doldurur;
  iki repo aynı vaka dosyasını tutar (`internal/mailer/testdata/recipient-name.json`,
  SHA-256 iki testte sabit).
