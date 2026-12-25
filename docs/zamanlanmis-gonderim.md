# Zamanlanmış gönderim

Bir liste, bir Keycloak grubu, tek kişi ya da bir haberin kitlesi için şimdi
yazılan, sonra giden gönderim. Gönderim hemen açılır (kimliği, şablon sürümü, değişkenleri ve
beyanları bellidir) ama kuyruğa satır yazmaz. Zamanı gelince alıcıları **o an**
okunur ve sıradan bir gönderim gibi kuyruğa girer.

## Uçlar

| Uç | Ne yapar |
|---|---|
| `POST /v1/mail_tasks/scheduled/list` | listeye ya da gruba gönderimi zamanlar: `POST /v1/mail_tasks` gövdesi + `scheduled_at` |
| `POST /v1/mail_tasks/scheduled/single` | tek postayı zamanlar: `POST /v1/mail_tasks/single` gövdesi + `scheduled_at` |
| `POST /v1/news_sends/scheduled` | haberi bir kitleye zamanlar: `POST /v1/news_sends` gövdesi + `scheduled_at` ([Haber](#haber)) |
| `PATCH /v1/mail_tasks/{id}/schedule` | bekleyen gönderimin `scheduled_at`, `body_variables` ya da `tracking`'ini değiştirir; verilmeyen alan aynı kalır |
| `POST /v1/mail_tasks/{id}/cancel` | bekleyen gönderimi iptal eder; ikinci iptal bir şey değiştirmez |
| `GET /v1/mail_tasks?status=scheduled` (ya da `fire_failed`, `cancelled`) | bekleyenleri (gidemeyenleri, iptal edilenleri) listeler; rapor ve CSV de aynı değerleri alır |

- Hemen gönderen uçlar (`POST /v1/mail_tasks`, `POST /v1/mail_tasks/single`,
  `POST /v1/news_sends`) `scheduled_at` almaz: gövdede varsa hiçbir şey göndermeden
  `422 schedule.wrong_endpoint` döner, `params.endpoint` zamanlayan uçtur.
  `POST /v1/news_sends` bu alana eskiden `409 schedule.not_supported` dönerdi.
  Zamanlama ayrı uçtadır, çünkü onu bilmeyen eski imaj alanı yok sayıp postayı
  hemen gönderirdi; ayrı uçta 404 döner.
- `scheduled_at` zorunludur (`400 validation.error`), RFC 3339'dur ve saat farkını taşır (`2027-01-05T09:00:00+03:00`).
  En erken 10 dakika, en geç 30 gün sonrası: `400 schedule.too_soon`
  (`params.earliest`), `400 schedule.too_far` (`params.latest`). Saat
  veritabanınındır.
- Yanıt `201 {id, status: "scheduled", scheduled_at, …}`.
- Gönderim, zamanlandığı andaki yayınlanmış **şablon sürümüyle** gider. Şablon
  sonra düzenlenirse gidecek posta değişmez.
- Şablon ve değişkenler zamanlarken ve değiştirirken denenir, listede örnek bir
  alıcıyla: `422 schedule.content_invalid` (`params.error`). Konunun ve HTML'in
  kullandığı her değişken `body_variables`'ta olmalıdır; boş bırakılan `""`
  olarak gönderilir. Bunlardan eksik, `null` ya da Zorunlu olup boş bırakılan
  `400 schedule.variables_missing` alır (`params.missing`, adları). Gönderimin
  şablon sürümünde geçmeyen, sonradan eklenmiş Zorunlu değişkene bakılmaz. Yalnız kutuya giden
  gönderimde hiçbirine bakılmaz: şablon çizilmez.
  `Email`, `FullName` ve `UnsubscribeUrl` sayılmaz: onları posta doldurur.
- Değişiklik zamanına 2 dakika kalana kadar yapılır (`409 schedule.firing_soon`);
  iptal son ana kadar yapılır. Alıcılar o sırada yazılıyorsa ikisi de
  `409 schedule.firing` alır. Beklemeyen gönderim `409 schedule.not_scheduled`.
  Alıcı ve şablon sürümü değişmez: gönderim iptal edilip yenisi yapılır.
- Değiştirirken `body_variables` bütündür, eskisinin yerine geçer: okunan
  nesne, değişen alanlarıyla geri gönderilir. Gönderim hassassa değişkenleri
  `null` okunur, o zaman her alan yeniden yazılır.
- `schedule.revision` her değişiklikte bir artar. İstek okuduğu değeri
  `revision` ile gönderirse, arada başkası değiştirdiğinde hiçbir şey değişmez:
  `409 schedule.changed` (`params.revision`, şimdiki). Gönderilmezse bakılmaz,
  son yazan kalır.
- Bekleyen gönderim duraklatılamaz ve sürdürülemez
  (`409 mail_task.not_started`); gittikten sonra sıradan gönderimdir.
- `GET /v1/mail_tasks/{id}` ve liste `schedule` döner: `scheduled_at`, `state`
  (`scheduled`, `firing`, `fired`, `fire_failed`, `cancelled`), `fired_at`,
  `attempts`, `error`, `next_attempt_at`, `template_version_id`, `revision`.
  Hemen giden gönderimde `null`. Gönderimin `status`'ü gidene kadar
  `scheduled`, gidemezse `fire_failed`, gitmeden iptal edilirse `cancelled`;
  sonuncusu `cancelled_at` taşır ve başarısız sayılmaz. Gittikten sonra iptal
  edilenin durumunu, her gönderimde olduğu gibi, alıcıları belirler.
- Kutuya da giden gönderim (`channels`,
  [`inbox.md`](inbox.md#elle-gönderim-manual_inbox_channel)) öğelerini zamanı
  gelince, satırlarla aynı işlemde yazar; kutu metni değiştirilemez.
- Öteki kurallar hemen giden gönderiminkidir: amaç, kategori, takip, ekler.
  Kişinin isteği `Idempotency-Key` alamaz
  (`400 mail_task.idempotency_key_not_allowed`).

**Kim zamanlar.** Hemen gönderebilen kişi, aynı kitleye. Ayrıca
`skynotify:mails:write` gerekir (`403 schedule.not_allowed`): zamanlayan,
gönderimini değiştirip iptal edebilmelidir. Değiştirme ve iptal, görev
işlemleriyle aynı kurala bağlıdır (kendi gönderimi, ya da doğrudan gönderen).

**Zamanlanamayanlar** `409 schedule.not_supported` alır ve hiçbir şey
göndermez: servis hesabının postası; Forms kaynağına gönderim, onaya sunulanı da;
core'da onaylanan haber; aşağıdaki anahtar kapalıyken haber ve Mail onayı isteği.
Onay isteyen bir gönderim zamanlanarak onaydan kaçamaz: zamanı onayla birlikte
istenir ([Mail onayı](#mail-onayı)).

## Haber ve onay anahtarı (`SKYNOTIFY_NEWS_APPROVAL_SCHEDULE`)

`off` (varsayılan) ya da `on`; başka değer açılışı durdurur. Panelde haberin ve
onaya sunulan gönderimin zamanı görünüp iptal edilebilene kadar kapalı kalır.
Listeye, gruba ve tek kişiye doğrudan zamanlama bu anahtara bakmaz.

Kapalıyken yeni zaman istenemez, `409 schedule.not_supported` döner ve hiçbir şey
yazılmaz:

- `POST /v1/news_sends/scheduled`;
- `scheduled_at` taşıyan `POST /v1/mail_approvals`, `…/resubmit`, `…/approve` ve
  `PATCH …/schedule`.

Zamansız sunma ve onay aynen çalışır. Anahtar açıkken istenmiş zaman geçerli
kalır: bekleyen gönderim zamanı gelince gider, iptal edilebilir, `send_now` ile
hemen gönderilebilir. Hiçbiri gitmesin isteniyorsa kapatmadan önce iptal edilir.

Panel, `GET /v1/news_sends/availability` `schedule_available`'a ve
`GET /v1/mail_tasks/tracking-mode` `approval_schedule_available`'a bakar.

## Haber

Yayımlanmış bir haber ya da duyuru ([gonderim-kaynaklari.md](gonderim-kaynaklari.md))
zamanı gelince kitlesine gider.

- **İçerik.** Kayıt zamanlandığı andaki sürümüyle saklanır ve öyle gider.
  Kayıt sonra düzenlenirse giden posta değişmez; gönderimin sayfası söyler:
  `source.changed: true`. Yeni sürümü almak için
  `PATCH …/schedule {"refresh_source": true}`.
- **Kitle.** core'dan zamanlarken (ekipler doğrulansın, sayılar görünsün diye)
  ve zamanı gelince yeniden sorulur. Kaydı o arada başka bir gönderimle alanlar
  `already_received` sayılır, ikinci kez almaz.
- **Yılın üyeleri.** Bir üyelik yılının üyelerine kurulan gönderim o yılı tutar
  (`source.year` kurulduğu andan bellidir). Zamanı geldiğinde yıl değişmişse ya da
  tanımlı yıl yoksa kimseye gitmez ve hemen vazgeçilir (`membership_year_over`);
  yeni yılın üyelerine ya da başka kitleye dönülmez.
- **Bir kez.** Bekleyen gönderim kaydı o kitleye tutar: aynı kayıt aynı kitleye
  ikinci kez zamanlanamaz ve hemen gönderilemez (`409 news_send.already_scheduled`,
  `params.task_id`). İptal edilen ya da gidemeyen gönderim artık tutmaz.
- **core yeni sürümü onaylarsa.** `POST /v1/news_sends/approved` aynı kaydı aynı
  kitleye gönderirse ve bekleyen gönderim henüz başlamadıysa, gönderim onaylanan
  sürüme geçer: kimliği, saati, göndereni ve takibi aynı kalır, eski
  sürüm gitmez. Konu, önizleme ve biçim onaydaki gibidir, gönderim zaten o
  sürümle kurulmuş olsa da; kişinin yazdığı kutu metni kalır. Yalnız kutuya
  kurulmuşsa e-posta kanalı da eklenir. Onaylanan metin gönderimin şablon
  sürümüyle o an denenir: çizilmiyorsa `422 schedule.content_invalid` (ya da
  `400 schedule.variables_missing`) döner, onay yazılmaz ve gönderim eskisi gibi
  kalır. Yanıt `201`, `status: "scheduled"`, `scheduled_at` ve bekleyen
  gönderimin kimliğidir; geçmişe `rescheduled` yazılır (`actor` onaylayan). Aynı
  sürümü yeniden onaylamak ya da eski bir onayın geç gelmesi bir şey değiştirmez.
  Alıcılar o an yazılıyorsa `503 news_send.schedule_firing` (`Retry-After`),
  gittiyse `409 news_send.already_sent`: haber yeniden postalanmaz.
- **Onaylanan metin değişmez.** core'un onayladığı gönderimde yalnız saat
  değişir; onay kaydı kalır. Başka metin, biçim, sürüm (`refresh_source`) ya da
  takip `409 schedule.approved` alır, hiçbir şey değişmez; aynı değerleri geri
  göndermek değişiklik sayılmaz. Kural Mail onayındakiyle birdir: onaylı,
  bekleyen isteğin de yerinde yalnız saati değişir. Başka metin için core'da yeni
  sürüm onaylanır ya da gönderim iptal edilip yenisi yapılır.
- **Değiştirme.** `body_variables` yerine `subject`, `preheader`, `format` ve
  `refresh_source` alır; yanlış alan `400 schedule.field_not_allowed`. Boş konu
  ya da önizleme metni kaydınkidir. Sürüm yenilenince kişinin yazdığı konu,
  önizleme ve kutu metni kalır, ötekiler yeni kayıttan gelir. Haber ile duyuru
  arasında değişen kayıt yenilenemez (`409 news_send.kind_changed`), çünkü ikisi
  ayrı kategoridir: gönderim iptal edilip yenisi yapılır.
- **Kim zamanlar.** Haberi hemen gönderebilen kişi. İki rolü de zamanı gelince
  hâlâ taşımalıdır.
- `GET /v1/news_sends/availability` `schedule_available` ile zamanlanabildiğini
  söyler.

## Mail onayı

Onaya sunulan gönderim de, ekip postası da, ileri bir saate istenebilir. Bekleyen,
isteğin kendisidir: gönderimi ancak zamanı gelince, onaylanınca olduğu gibi,
açılır. O ana kadar `task_ids` boştur ve görev listesinde yer almaz.

| Uç | Zamanla ilgili ne yapar |
|---|---|
| `POST /v1/mail_approvals`, `…/{id}/resubmit` | `scheduled_at`: istenen zaman |
| `POST …/{id}/approve` | istenen zamanla onaylar; onaylayan `scheduled_at` ile değiştirir ya da `send_now: true` ile hemen gönderir (ikisi birden `400 validation.error`) |
| `POST …/{id}/accept` | onaycının düzenlemesini kabul eder, istenen zamanda gider |
| `PATCH …/{id}/schedule` | onaylanmış, bekleyen isteğin zamanını değiştirir (`scheduled_at`) ya da hemen gönderir (`send_now`, yarım dakika içinde); yalnız `skynotify:mails:approve` |
| `POST …/{id}/cancel` | bekleyeni iptal eder; isteği sunan ya da onaylayabilen |

Onaylayanın gördüğü sürüm ve isteği geri çekme zamana bağlı değildir:
[Onaylanan sürüm ve geri çekme](#onaylanan-sürüm-ve-geri-çekme).

- Yanıtta `schedule`: `scheduled_at`, `state` (`proposed` istenen, `scheduled`
  onaylandı ve bekliyor, `fired`, `fire_failed`, `cancelled`), `fired_at`,
  `attempts`, `error`, `next_attempt_at`. Onaylanınca giden istekte `null`.
  İsteğin `state`'i beklerken de `approved`'dur.
- **Onaysız gitmez.** Zamanı onaylanmadan gelen istek hiçbir şey göndermez:
  `fire_failed`, `approval_missing`; sunana bir kez haber verilir. İstek süresi
  dolana kadar onay bekler ve yeni bir zamanla ya da `send_now` ile
  onaylanabilir. İkisi de verilmezse `409 mail_approval.schedule_passed`.
- **Onaylanan neyse o gider.** Onayda gönderimin şablon sürümü, kitlesi,
  değişkenleri, kanalları, kutu metni, takibi ve beyanları özetlenir
  (`approved_hash`). Zamanı gelince özet tutmuyorsa hiçbir şey gitmez: onay
  düşer (`dropped`), istek yeniden onay bekler ve onaylayanlara haber gider.
  İsteği sunan, bekleyen isteği `resubmit` ile değiştirirse onay o anda düşer.
- **Zamanı gelince** kitle, core'un tercihleri, izin süzgeci ve ekip liderliği
  onaydaki gibi yeniden sorulur. Liderliği biten ekip çıkarılır ve sunana hangi
  ekibin çıkarıldığı `mail.approval-resolved` ile yazılır; hiçbiri kalmazsa
  gönderim yapılmaz (`leadership_lost`). Sunanın hesabı duruyor ve açık olmalıdır.
- **Bir kez.** Gönderimler, kutu öğeleri, `fired` işareti ve olay, istek
  kilitliyken tek işlemde yazılır. Yarıda ölen süreç hiçbir şey bırakmaz, ikinci
  süreç isteği artık bekler bulmaz.
- Zaman burada sürecin saatiyle ölçülür (Mail onayının öteki süreleri gibi).
- Vazgeçilen ya da iptal edilen istek `resubmit` ile yeniden sunulabilir.
- `mail.approval-requested` ve `mail.approval-resolved` şablonları `ScheduledAt`
  alır (İstanbul saati). Doluysa gönderim daha gitmemiştir; onaylanınca giden ve
  zamanı gelip gitmiş istekte boştur. Bu yüzden çıkarılan ekibi yazan ikinci
  `approved` haberinde boş gelir, `DecidedBy` isteği onaylayan kişidir. İptalde
  `Decision` `cancelled`'dır.

### Onaylanan sürüm ve geri çekme

- **Sürüm.** Yanıtta `revision` isteğin başına gelen her şeyle artar (düzenleme,
  yeniden sunma, karar). Onaylayan okuduğu değeri `approve`, `return` ve
  `reject` gövdesinde `revision` ile geri gönderir; geri gönderilen düzenlemeye
  karar veren sunan da `accept` ve `decline` gövdesinde. İstek o arada değiştiyse
  hiçbir karar verilmez: `409 mail_approval.changed`, `params.revision` şimdiki
  sürümdür; istek yeniden okunur. Aynı sürüm başkasınca onaylanmışsa ikinci onay
  `200` alır, bir şey değiştirmez.
- `revision` **sonraki sürümde zorunlu olacak**. Şimdilik gönderilmezse karar
  eskisi gibi, bakılmadan verilir. Hangi kararın sürüm bildirmeden verildiği
  geçmişte görünür: olayın `seen_revision` alanı boştur. Geri çevrilen bayat karar
  log'da `event=mail_approval_stale_decision` olarak yer alır.
- **Geri çekme.** `POST …/{id}/withdraw`: isteği sunan, onay bekleyen (`pending`)
  isteğini geri alır. `state` `withdrawn` olur, artık karara bağlanamaz ve süresi
  dolmaz; kimseye posta gitmez, onaylayanların kutusundaki öğe kalkar. İkinci kez
  geri çekmek bir şey değiştirmez, `resubmit` ile yeniden sunulur. Başkasının
  isteği `403 mail_approval.not_submitter`, bekler durumda olmayan
  `409 mail_approval.state_conflict` alır.
- Göçler: `20261225100000` (`withdrawn` durumu ve olayı), `20261225100100`
  (`seen_revision`). Önceki imaj geri çekilmiş isteği gösterir ama yeniden
  sunduramaz. Göçün geri alınması geri çekilmişleri `declined` yapar.

## Tetikleme

Her süreç 30 saniyede bir zamanı gelmiş gönderimlere bakar
(`handlers.ScheduleRunner`). Lider yoktur, hangi sürecin alacağına veritabanı
karar verir:

1. **Alma.** `FOR UPDATE SKIP LOCKED` ile bir gönderim 5 dakikalık kirayla
   alınır (`firing`). İki süreç aynı gönderimi aynı anda almaz.
2. **Denetim.** Gönderen Keycloak'tan okunur: hesabı duruyor ve açık mı, bu
   kitleye gönderen rolü hâlâ taşıyor mu. Sonra liste, grubun üyeleri ve core'un
   tercih yanıtları okunur. Çıkışlar ve bastırma listesi satırlar yazılırken
   uygulanır.
3. **Yazma.** Bütün kuyruk satırları, `fired` işareti ve olay **tek işlemde**
   yazılır, ancak gönderim hâlâ bu sürecinse.

Bu yüzden:

- Yarıda ölen süreç hiç satır bırakmaz; kira dolunca başka süreç baştan alır.
- Yavaş kalıp kirasını yitiren süreç hiçbir şey yazamaz.
- Yanıtı kaybolan bir commit ikinci kez göndermez: gönderim artık `firing` değildir.
- Sürecin saati yanlışsa etkisi olmaz: zamanı veritabanı ölçer.
- Kapanan süreç elindeki gönderimi denemesini saymadan hemen bırakır.

`MAIL_SENDER=paused` tetiklemeyi durdurmaz, satırlar kuyrukta bekler.

## Gidemezse

Keycloak ya da core yanıt vermezse hiçbir şey gönderilmez. 1, 2, 5, sonra 10
dakikada bir, zamanından 2 saat sonrasına kadar yeniden denenir; bu sürede
`status` `scheduled`, `schedule.error` son hatadır. Yeniden denemekle
düzelmeyen nedende hemen vazgeçilir. Vazgeçilen gönderim hiç satır yazmamıştır
ve kendiliğinden gitmez; istenirse yenisi yapılır.

| `schedule.error` | Anlamı | Yeniden denenir mi |
|---|---|---|
| `keycloak_unavailable` | Keycloak yanıt vermedi | evet |
| `preference_unavailable` | core tercihleri vermedi | evet |
| `record_unavailable` | haberin kaydı okunamadı | evet |
| `internal_error` | başka bir hata | evet |
| `sender_not_allowed` | gönderenin hesabı yok, kapalı ya da rolü taşımıyor | hayır |
| `leadership_unavailable` | core ekip liderliğini vermedi (ekip postası) | evet |
| `approval_missing` | zamanı onaydan önce geldi; istek hâlâ onaylanabilir | hayır |
| `leadership_lost` | isteği sunan seçilen ekiplerin artık lideri değil | hayır |
| `template_republished` | onaylanan isteğin şablonu sonradan yeniden yayınlandı | hayır |
| `record_archived` | haber artık yayında ya da herkese açık değil | hayır |
| `membership_year_over` | haberin gideceği üyelik yılı artık geçerli değil ya da şu an tanımlı yıl yok | hayır |
| `not_enabled` | bu tür gönderim kapatılmış (`SKYNOTIFY_NEWS_SEND`, onaylı istekte `MANUAL_INBOX_CHANNEL` ya da ekip postası) | hayır |
| `audience_unavailable` | liste arşivlenmiş ya da grup, haberde ekip silinmiş | hayır |
| `audience_empty` | listede ya da grupta posta gönderilebilecek kimse yok ([atlanan üyeler](gonderim-motoru.md#grubun-atlanan-üyeleri)); yalnız kutuya giden gönderimde öğe alacak kimse yok; haberi almamış kimse kalmamış | hayır |
| `template_unavailable` | şablon arşivlenmiş | hayır |
| `content_invalid`, `content_gone` | posta oluşturulamıyor, içeriği silinmiş | hayır |
| `category_unknown` | kategorinin ekibi artık yok | hayır |
| `too_late` | zamanının üzerinden 2 saatten çok geçti, hiçbir süreç deneyemedi | hayır |
| `account_erased` | silinen hesaba gidecekti ya da onu anıyordu | hayır |
| `restored` | yedekten geri yüklenmişti | hayır |

Vazgeçilince `mail_task_events`'e `schedule_failed`, motorun son 24 saatine
`schedule_failures` yazılır ve gönderene `mail.schedule-failed` anahtarlı
**sistem** şablonuyla posta gider. Tetikleme dışında durdurulan iki neden
ayrılır: `account_erased` ikisine de yazılır, `restored` yalnız
`mail_task_events`'e; ikisinde de posta gitmez. Mail onayı isteğinde olay
isteğin geçmişindedir (`mail_approval_events`). Şablon yoksa posta gitmez,
panel ve log yine söyler. Değişkenleri: `TemplateName`, `AudienceName`,
`ScheduledAt` (İstanbul saati, metin), `Reason` (yukarıdaki kod), `ReasonText`
(Türkçe cümle), `SendUrl`. Gönderenin hesabı kapalıysa, adresi doğrulanmamışsa ya da Keycloak o
an yanıt vermiyorsa posta gitmez.

Ölçüler ve özet: [gonderim-motoru.md](gonderim-motoru.md#motorun-durumu-ve-ölçüleri).
`skynotify_schedules_due` zamanı (`scheduled_at`) gelmiş ama gitmemiş
gönderimleri sayar, yeniden denenen de içindedir. Birkaç dakika sıfırdan büyük
kalması, hiçbir sürecin tetiklemediğini ya da Keycloak'ın veya core'un yanıt
vermediğini gösterir.

## Saklama, hesap silme, geri yükleme

- Bekleyen gönderimin içeriğine, değişkenlerine ve takibine süre dolumu
  dokunmaz. Süreler gittiği, gidemediği ya da iptal edildiği andan sayılır.
- Tek postanın alıcısı gidene kadar gönderimin kendisinde durur
  (`schedule_recipient_name`, `schedule_recipient_email`), gidince kuyruk
  satırındadır; gidemeyen ya da iptal edileninki içeriğiyle birlikte silinir.
- Hesap silme, silinen kişiye gidecek ya da onu anan bekleyen gönderimi
  durdurur (`account_erased`). Alıcıları o sırada yazılıyorsa bekler, sonra
  kişiye yazılan satırı siler. Silinen kişinin başkaları için zamanladığı
  gönderim zamanı gelince `sender_not_allowed` olur. Zamanı bekleyen onaylı istek,
  sunanı silinince de durur.
- Yedekten geri yüklemede `queue-close-restored` yedeğin getirdiği zamanlanmış
  gönderimlerden vazgeçer (`restored`):
  [data-lifecycle.md](data-lifecycle.md#backup-and-restore).

## Göç ve geri dönüş

`20261223120000` (sütunlar, yalnız ekleme), `20261223120100` (zamanı gelenleri
bulan kısmi indeks, `CONCURRENTLY`) ve `20261223120200` (`schedule_revision`
sütunu ve `mail_task_status()`'ün `cancelled` değeri).

**İmajı geri almadan önce** paneldeki Zamanla düğmesini kapatın, sonra bekleyen
tek postaları iptal edin (`GET /v1/mail_tasks?status=scheduled&kind=single`).
Eski imaj:

- zamanlama uçlarını bilmez: yeni zamanlama 404 alır, hiçbir şey gitmez;
- bekleyeni iptal edemez (`409 mail_task.not_bulk`);
- hesap silmede bekleyen tek postanın alıcısını bulamaz: yeni imaj dönünce
  silinen kişiye posta gidebilir;
- silinen kişiyi anan liste gönderiminin değişkenlerini boşaltır ama gönderimi
  durdurmaz: içinde kişi adı geçen bekleyen duyuruyu da iptal edin.

Haber zamanlaması için `20261224110000`, `20261224110100` (kaydı kitleye tutan
tekil indeksin gidemeyen gönderimi saymayan yenisi) ve `20261224110200`. **Bu
sürümden önceki imaja dönmeden önce** bekleyen haber gönderimlerini de iptal
edin: o imaj böyle bir gönderimi alıcısız tek posta sanar. Göçün geri alınması
bekleyen haber gönderimlerini kendisi iptal eder.

Mail onayı için `20261224120000` (sütunlar), `20261224120100` ve `20261224120200`
(olay türleri), `20261224120300` (denetimlerin doğrulanması). **Bu sürümden önceki
imaja dönmeden önce** zaman isteyen ve henüz karara bağlanmamış istekleri karara
bağlayın: o imaj zamanı bilmez ve onaylanınca hemen gönderir. Onaylanmış ve bekleyen
istekleri göndermez, yeni imajı beklerler (2 saatten çok beklerse `too_late`).
Göçün geri alınması ikisini de `expired` yapar, sebebini isteğin geçmişine yazar ve
kimseye posta göndermez.

Zamanlamayı hiç bilmeyen imaj zamanlanmış gönderimi tetiklemez. Kalan gönderimler yeni imajı bekler;
2 saatten çok beklerse `too_late` olur. Göçün geri alınması bekleyen
gönderimleri iptal eder.
