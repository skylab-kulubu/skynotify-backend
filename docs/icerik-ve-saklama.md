# Gönderilen içerik ve hesapsız alıcıların saklaması

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Gönderilen içerik (`MAIL_CONTENT_RETENTION_DAYS`)

Her kuyruk satırı alıcısının postasını (konu, düz metin, HTML) tutar.
`GET /v1/mail_tasks/{id}/queue/{itemId}/content` bunu gösterir
(`Cache-Control: no-store`).

- **Kim görür ([ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)):**
  `skynotify:mails:read` sahibi her gönderimin içeriğini görür: gönderen kim
  olursa olsun, toplu ya da tekil, hassas ya da değil. **Hiçbir şey
  maskelenmez**: giriş kodu, tek kullanımlık bağlantı, IP adresi dahil posta
  gönderildiği gibi saklanır ve gösterilir. Gönderene, gönderim türüne ya da
  başka bir role bağlı kural yoktur; `restricted` ve `pending` artık dönmez.
- `access`: `available` (gönderildiği gibi), `masked` (eski sürümün
  süpürücüsünün maskelediği hassas gönderim: ham posta saklanmadığı için öyle
  kalır; `masked_by`, `masked_variables`), `expired` (saklama süresi doldu),
  `not_kept` (hassas gönderimin içeriği boşaltılmış: 2026-10-13 11:16'dan
  maskelemeye kadar, ya da güvenle maskelenemedi; geri gelmez), `unavailable`
  (Account erasure boşalttı ya da hiç render edilmedi). Alanlar yalnız
  `available` ya da `masked` iken doludur.
- **Hassas gönderim** artık içeriği gizlemez; iki şey söyler: bağlantıları
  sayılmaz (yalnız piksel, [ADR 0074](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0074-skymail-records-opens-and-clicks-per-person-and-members-object-in-account-center.md)) ve her içerik açılışı
  `sent_content_views`'a yazılır (`masked_by` `none`: gönderildiği gibi;
  yazılamazsa içerik dönmez). Gönderim listesi ve ayrıntısı hassas
  gönderimin `body_variables`'ını dönmez: değerleri (kod, bağlantı) alıcı
  alıcı, kaydedilerek açılır. Her gönderim `content_sensitive` (bool,
  `mail_task_content_sensitive()`) taşır; ekran hassas gönderimde "Kim
  açtı" bölümünü buna göre gösterir.
- Hassaslık gönderim anında `mail_tasks.content_sensitive_at_send`'e
  kopyalanır; anahtarı o anda kilitliyse şablon ne derse desin `true`
  yazılır. Gönderim, bu kopya **ya da** şablonun şimdiki değeri ya da
  kilitli anahtar hassas diyorsa hassastır. Şablon `content_sensitive`'i
  belirtmezse tekil posta hassas, toplu gönderim değildir.
- **Kilitli hassas:** `keycloak.*`, `account.*`, `auth.*`, `login.*`,
  `otp.*`, `core.contact-consent-confirm`, `event.ticket-created`,
  `event.reminder` ve anahtarında `login`, `code`, `otp`, `reset`, `verify`,
  `confirm`, `token`, `magic`, `invite`, `ticket`, `link`, `giris`, `kod`,
  `dogrulama`, `sifre`, `parola`, `baglanti`, `davet`, `onay` gibi bir sözcük
  geçen her şablon. Go listesi `internal/handlers/content_sensitivity.go`,
  veritabanınınki `template_key_content_locked()`; bir test ikisini eşit
  tutar.
- Template seed'in `sensitive_variables` listesi (kimlik bilgisi taşıyan
  değişkenler) saklanmaya devam eder; artık bir şey maskelemez.
- **Kim açtı:** `GET /v1/mail_tasks/{id}/content-views` gönderimin hassas
  içeriğinin her açılışını en yeniden eskiye döner (sayfalı `_start`/`_end`,
  `X-Total-Count`, `Cache-Control: no-store`): `actor` (`sub`, `name`),
  `queue_item_id`, `masked_by` (`none`, ya da eski maskeli içerik için
  `variables`/`patterns`), `masked_variables`, `created_at`. Alıcının adı ve
  adresi dönmez. Yalnız `skynotify:audit:read` okur (yalnız
  DK). İçeriği açan rol (`skynotify:mails:read`) bu rolü vermez: denetçi
  olmayan okur (ADMIN, YK) kaydı okuyamaz (Microsoft Purview Audit Reader,
  NIST SP 800-53 AU-9(4)). Ayrım role göredir, kişiye göre değil: DK ikisini
  de taşır, kendi açılışlarının kaydını da okur. Silinen hesabın açılışı `Silinmiş kullanıcı` döner.
  Rol e-skylab-keycloak'ta tanımlanır ve DK'ya bir kez tohumlanır; rol yokken
  uç kimseye açık değildir (zararsız).
- Zamanlanmış gönderimde süre gittiği, gidemediği ya da iptal edildiği andan
  sayılır; zamanını bekleyen gönderimin içeriğine dokunulmaz
  ([`docs/zamanlanmis-gonderim.md`](zamanlanmis-gonderim.md)).
- Süpürücü beş dakikada bir `MAIL_CONTENT_RETENTION_DAYS` (varsayılan `365`,
  1–3650) dolmuş gönderimlerin içeriğini boşaltır (hassas ya da değil), sonra
  `SENT_CONTENT_VIEWS_RETENTION_DAYS`'ten (varsayılan `730`, 2 yıl;
  1–3650) eski `sent_content_views` satırlarını siler. Geçersiz
  değer açılışı durdurur. Saklama süreleri değişmedi.
- **Geri dönüş:** maskelemeyi kaldıran sürümden önceki imaja dönmek
  maskelemeyi geri getirir:
  süpürücü o ana dek gönderildiği gibi saklanan hassas gönderimleri maskeler
  (geri gelmez). `20261202170000` down'ı `none` kayıtlarını silmez.
  `20261013140000` down migration'ı koşturulmaz (açılış kaydını siler).

## Hesapsız alıcıların saklaması (`SKYNOTIFY_RECIPIENT_RETENTION`)

Saklama süreleri kararının ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md)) üç satırı:
"arşivlenmiş elle listenin alıcıları: arşivden 1 yıl sonra", "alıcı başına
gövdesiz durum kaydı: üyede hesapla birlikte, konukta konuk süresince" ve
"sistem postası değişkenleri (sıfırlama ve doğrulama bağlantıları): 30 gün"
(kural 4).
ADR'den sapma: "konukta konuk süresince" yerine hesabı olmayan kişinin süresi
gönderimin içerik süresidir (`MAIL_CONTENT_RETENTION_DAYS`, varsayılan 365).
Liste arşivi hesapları ve üyeleri etkilemez: 1 yıl sonra yalnız hesapsız kişilerin üyelikleri gider.

| Değişken | Varsayılan | Anlamı |
|---|---|---|
| `SKYNOTIFY_RECIPIENT_RETENTION` | `dry-run` | `off`, `dry-run` ya da `apply`; başka değer açılışı durdurur |
| `SKYNOTIFY_RECIPIENT_RETENTION_MAX_ROWS` | `50000` | fren: bir apply'da silinecek liste üyeliği ya da alıcı, boşalacak kuyruk satırı, onay kişisi ya da Forms yanıtlayanı, maskelenecek değişken ya da değişiklik kaydı, değişkenleri boşalacak hassas gönderim sınırı (1–10.000.000); başka değer açılışı durdurur |

- **Kurallar** (her liste, gönderim ve onay isteği kendi işleminde):
  1. 1 yıldan önce arşivlenmiş elle listede hesabı olmayan kişinin
     üyeliği (`mailing_list_recipients`) silinir; başka hiçbir listede
     olmayan `recipients` satırı da silinir. Hesabı olan kişinin ve
     Keycloak'ın yanıt vermediği adresin üyeliği kalır. 1 yıldan sonra geri
     alınan listede yalnız onlar vardır.
  2. İçeriği süpürücünün boşalttığı gönderimin (`content_cleared_at`)
     hesapsız alıcı satırlarında `recipient_email` ve `recipient_full_name`
     boşalır; `error`'daki adres `••••••` olur, kodlar kalır. Satır kalır,
     gönderimin sayıları değişmez. Gönderim bir Forms anlık görüntüsünden
     yapıldıysa hesapsız yanıtlayanlar (`mail_form_source_recipients`) da
     yerinde boşalır (`cleared_at`). Boşalan adresin kişi geçmişi okuma
     kayıtları (`recipient_history_views`, adresin SHA-256'sı) aynı işlemde
     silinir (`history_views_deleted`; frene girmez), hesap silmedeki gibi.
     Haberden gönderimin satırı
     (`source_ref`) adresini korur: kaydın "bir kez" indeksi
     (`idx_mail_queue_news_once`) ona dayanır; core'un kitlesi zaten
     hesaplardır.
  3. Bitmiş (onaylanmış, reddedilmiş, geri çevrilmiş, süresi geçmiş),
     `MAIL_CONTENT_RETENTION_DAYS` boyunca değişmemiş ve gönderimlerinin
     içeriği boşalmış Mail onayı isteğinin hesapsız kişileri
     (`mail_approval_recipients`, isteğin Forms anlık görüntüsünün
     yanıtlayanları) yerinde boşalır (`cleared_at`): sırası kalır,
     `task_ids[i]` yine `recipients[i]`'nin gönderimidir. Bu kişilerin
     `body_variables` ve olayların `changes` alanındaki adresleri `••••••`
     olur (`changes`'te maskelenen adresin yanındaki ad da boşalır); istek
     ve olayları silinmez.
  4. Hassas gönderimin (`mail_task_content_sensitive()`: Keycloak'ın
     doğrulama/sıfırlama postaları, kod ya da tek kullanımlık bağlantı
     taşıyan her şablon, içeriği hakkında bir şey söylemeyen tekil posta)
     değişkenleri (`mail_tasks.body_variables`: bağlantı, kod) gönderim
     oluşturulduktan **30 gün** sonra `{}` olur; kuyrukta gidecek satırı
     kalmamış ve içeriği henüz boşalmamış olmalı. Alıcı başına oluşturulmuş
     posta (konu, metin, HTML) `MAIL_CONTENT_RETENTION_DAYS` boyunca kalır.
     Sayılar `sensitive_sends`, `sensitive_variables_cleared` (frene girer).
     Hesap sorulmaz; Keycloak'a bağlı değildir.
- **Hesabı olan kişiye dokunulmaz** ([ADR 0062](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0062-retention-periods-and-periodic-destruction.md): "üyede hesapla birlikte";
  hesap silme siler). Satır yalnız şu üçü birden doğruysa boşalır:
  `recipient_sub` boş; SkyNotify adresi hiçbir yerde bir `sub`'a bağlamamış
  (başka bir kuyruk satırı, bastırma kaydı); Keycloak'ta adresi birincil
  adresi, kullanıcı adı, okul (`schoolEmail`) ya da kişisel
  (`personalEmail`) adresi olan hiçbir kullanıcı yok (etkin olmayan ve
  doğrulanmamış da sayılır; şüphede satır kalır). Kulübün kendi alan
  adlarındaki adresler (`yildizskylab.com`, `skyl.app` ve alt alanları)
  kişi verisi değildir: hiç sorulmaz, boşalmaz, maskelenmez
  (`addresses_club`). Adres sayılan yalnız gerçek adrestir: bağlantı içindeki
  `@` (`youtube.com/@…`, `x.com/@…`) ve Mastodon tanıtıcısı
  (`@kisi@sunucu.tld`) adres sayılmaz; `mailto:` bağlantısındaki adres
  sayılır. Keycloak yanıt vermezse adres o koşuda bekler
  (`addresses_unknown`), ertesi gün yeniden sorulur. Bir koşu en çok 2000
  liste, 2000 gönderim, 2000 istek ve 2000 adres sorar; adresler liste
  liste, gönderim gönderim, istek istek, en eskiden başlayarak sorulur
  (sığmayan birim ertesi güne kalır: `addresses_deferred`). Hesabı olduğu
  bulunan satır işaretlenir (`account_at`, `mail_queue.recipient_account_at`)
  ve bir daha sorulmaz; böylece hesaplı adresler her koşuyu doldurmaz.
  `recipients` satırının adresi değişirse işaret silinir. Bir gönderimin ya
  da isteğin bütün kişileri kararlaşınca (`recipient_retention_at`) bir daha
  bakılmaz; istek sonradan değişirse yeniden bakılır.
- **Zamanlama, kilit, dry-run, fren, makbuz:** takip saklamasının kalıbı
  (aşağıda, "Saklama"): açılışta ve saatte bir "zamanı geldi mi" denetlenir,
  aynı kipte son 23 saatte bitmiş bir koşu yoksa koşar; oturum advisory
  lock'u `skynotify-backend recipient retention`; dry-run aynı ifadeleri
  çalıştırıp geri alır, apply önce dry-run'ı koşar; sayılardan biri freni
  aşarsa apply hiçbir şey değiştirmez (`refused_large`, `"alarm":"recipient_retention_brake"`;
  dry-run'da `would_refuse_large`). Her koşu `recipient_retention_runs`'a
  kip, zaman, durum (`ok|partial|refused_large|would_refuse_large|failed`;
  Keycloak'ın yanıtlamadığı adres ya da başarısız işlem `partial`) ve
  sayılar yazar: `lists`, `list_memberships_deleted`, `recipients_deleted`,
  `sends`, `queue_rows_cleared`, `sends_decided`, `approvals`,
  `approval_recipients_cleared`, `approval_json_masked`,
  `approvals_decided`, `form_recipients_cleared`, `history_views_deleted`,
  `sensitive_sends`, `sensitive_variables_cleared`,
  `account_rows_marked`, `addresses`,
  `addresses_club`, `addresses_tied`, `addresses_with_account`,
  `addresses_without_account`,
  `addresses_unknown`, `addresses_deferred`, `failed`. Kişi, adres ya da ad
  yoktur. Aynı sayılar `"event":"recipient_retention_run"` günlük
  satırındadır.
- **Açılış:** varsayılan `dry-run`; ilk makbuzlar okunur, sayılar beklenenle
  uyuşunca `apply`'a alınır. Kilit: `MAIL_CONTENT_RETENTION_DAYS` dolmamış
  hiçbir gönderimin alıcısına ve bitmemiş hiçbir isteğe dokunulmaz; kural 4
  yalnız 30 günü dolmuş hassas gönderimin değişkenlerini boşaltır. Kip
  `dry-run`'da kaldıkça kural 4 de yalnız sayar.
- **Geri dönüş:** imajı eskiye döndürmek yeterli (eski imaj yeni sütunları
  okumaz). Boşalan ve silinen satırlar hiçbir geri dönüşte geri gelmez.
  `20261124180000` down migration'ı boşalmış onay kişilerine ve Forms
  yanıtlayanlarına yer tutucu adres (`saklama-suresi-doldu-<sıra>@invalid`)
  yazar, sonra eski kısıtları geri koyar.

Makbuzlar (production sunucusunda, salt okunur):

```bash
docker service logs --raw --since 168h "$SERVIS" 2>&1 | grep -F '"event":"recipient_retention_run"'
```
