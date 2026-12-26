# Gönderim amacı, rıza, toplu postada tercih ve çıkış

Bu belgedeki bölümler eskiden README'deydi; metin taşındı, yalnız iç atıflar çıkarıldı. Metnin andığı öbür bölümlerin (ör. "Gönderen şeritleri", "Toplu postada tercih") hangi belgede olduğunu README'nin [bölüm dizini](../README.md#bölüm-dizini) gösterir; kod ve göç yorumlarındaki `README, "…"` göndermeleri de oradan bulunur.

## Gönderim amacı ve kategori (`SKYNOTIFY_MAIL_PURPOSE`)

Her posta bir gönderim akışındadır ve akışı gönderimin **amacı** belirler,
kuyruk önceliği belirlemez ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)). `islem` akışı `hesap@` ve `bilgi@`'dır: tercihe ve çıkış kaydına bakmaz,
`List-Unsubscribe` taşımaz. Takip amaca bağlı değildir, takip kurallarına
tabidir (`SKYNOTIFY_TRACKING`, `_OPERATOR`, `_SYSTEM`; bütün postalar
takipli). `duyuru` akışı duyuru kutusudur:
her posta core'un bir kategorisini taşır, tercihe ve çıkış kaydına
uyar, tek tık başlığını ve gövdede görünür bağlantıyı taşır.

| `SKYNOTIFY_MAIL_PURPOSE` | |
|---|---|
| `off` (ya da boş, varsayılan) | alanlar yok sayılır, hiçbir gönderime amaç yazılmaz, akışı bugünkü gibi öncelik belirler, künye satırı eklenmez |
| `on` | kişinin her gönderimi ve onay isteği amaçla yazılır; akışı amaç belirler; künye satırı eklenir |

Başka değer açılışı durdurur; açılış logu `mail_purpose` alanını yazar.
Arayüz bayrağı `GET /v1/mail_tasks/tracking-mode` ve `/summary`'nin
`purpose_available` alanından okur.

**İstek alanları** (`POST /v1/mail_tasks`, `/single`, `/form-source`,
`/scheduled/list`, `/scheduled/single`,
`POST /v1/mail_approvals`, `POST /v1/mail_approvals/{id}/resubmit`):

| Alan | |
|---|---|
| `purpose` | `islem` ya da `duyuru` |
| `category` | `duyuru`'da zorunlu, `islem`'de yasak: `club:duyuru`, `club:haber`, `team:<Keycloak grup id>:duyuru`, `team:<id>:haber`. Grup id'si UUID'dir, küçük harfle yazılır. Grubun gerçekten ekip olup olmadığını core söyler |
| `transactional_statement` | `islem`'de zorunlu ve `true`: "bu posta alıcının kendi başvurusu ya da işlemi hakkındadır". `duyuru`'da yok sayılır |
| `commercial_content_absent` | "Postanın asıl amacı tanıtım değildir" beyanı ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)): kısa sponsor teşekkürü ve logo serbesttir; indirim kodu, şirket iş ilanı, satış ya da çekiliş postayı tanıtım yapar. `false` postayı tanıtım postası yapar: `SKYNOTIFY_PROMOTIONAL=on` iken `duyuru`'da kabul edilir ve posta yalnız tanıtım izni verene gider ("Tanıtım postası ve hesapsız liste alıcısı"); bayrak kapalıyken ve `islem`'de her zaman reddedilir. `duyuru`'da `true` saklanır; `SKYNOTIFY_BULK_PREFERENCE=on` iken amacını `duyuru` diye adlandıran gönderimde zorunludur (`400 mail_task.commercial_statement_required`; amaç adlandırmayan eski istemci varsayılanını alır). `islem`'de `true` yok sayılır |
| `own_event_statement` | Liste ya da Keycloak grubuna `duyuru`'da, `SKYNOTIFY_LIST_CONSENT=on` iken: "Bu posta listenin oluşturulduğu etkinlik ya da çalışmayla ilgilidir" beyanı. Gönderimle, göndereni ve zamanıyla saklanır (`mail_tasks`, `mail_approvals`). Beyanlı posta listenin hesapsız adresine duyuru rızası aranmadan, yine `duyuru` akışında çıkış bağlantısıyla gider. Bayrak kapalıyken, kişiye, Forms kaynağına ve `islem`'de yok sayılır |

`POST /v1/mail_approvals` ve `/resubmit` bir de `from_form` alır: `true` ise
kişileri Forms'un eski aktarımı getirmiştir (adresleriyle; Forms kaynağı
kimliği yoktur). İstekte saklanır, `from_form` olarak döner ve yalnız kişilere
giden istekte sayılır. Kişilere yeniden sunulan istekte bir kez yazıldıktan
sonra kalkmaz; bu alandan önceki istekler `false` döner.

**Kurallar** (hepsi `400`, hiçbir şey kuyruğa girmez):

| Durum | Kod |
|---|---|
| liste ya da Keycloak grubuna (doğrudan ya da onay isteğiyle) `islem` | `mail_task.purpose_not_allowed` |
| `from_form: true` olan onay isteğine `duyuru` (amaç yazılmazsa da) | `mail_task.purpose_not_allowed` |
| `islem` ama `transactional_statement` yok ya da `false` | `mail_task.transactional_statement_required` |
| `commercial_content_absent: false`, `islem`'de ya da `SKYNOTIFY_PROMOTIONAL` kapalıyken | `mail_task.commercial_content_not_allowed` |
| `islem` + `category` | `mail_task.category_not_allowed` |
| `duyuru` ama `category` yok | `mail_task.category_required` |
| `category` core'un biçiminde değil | `mail_task.category_invalid` |
| `purpose` olmadan `category` ya da bir beyan | `mail_task.purpose_required` |
| `SKYNOTIFY_BULK_PREFERENCE=on` iken `duyuru` ama `commercial_content_absent` yok | `mail_task.commercial_statement_required` |
| `purpose` `islem`/`duyuru` dışında | `mail_task.purpose_invalid` |

Denetim sırası: önce `purpose_required`, sonra `commercial_content_not_allowed`,
sonra `purpose_invalid`, en son amacın kendi kuralları (`islem`: hedef,
kategori, beyan; `duyuru`: kategori, sonra beyan). `SKYNOTIFY_BULK_PREFERENCE=on`
iken kategorinin core'da gerçekten bir ekip olduğunu core söyler; olmayan ekip
`400 mail_task.category_unknown` döner ("Toplu postada tercih"). Forms kaynağının birebir tekrarı aynı amacı taşımalıdır: amacı
değişen tekrar başka bir istektir, `409 form_source.consumed` döner. Liste ya
da gruba giden onay isteği onaylanırken saklı amaç yeniden denetlenir:
`duyuru` değilse `duyuru` + `club:duyuru` gider.

`islem` yalnız iki hedefte seçilebilir: kişilere tek tek (`/single`, kişilere
onay isteği) ve Forms yanıtlayanlarına (`/form-source`, Forms kaynaklı onay
isteği). `islem` gönderim de öteki operatör gönderimleri gibi takip edilir
(`SKYNOTIFY_TRACKING_OPERATOR=on` iken her zaman; gizli/hassas şablon ve
alıcıdan yapılan bağlantı kuralları aynı). Servisin `islem` postası
`SKYNOTIFY_TRACKING_SYSTEM` kuralıyla kalır.

**Varsayılanlar.** Alanları göndermeyen kişi gönderimi `duyuru` +
`club:duyuru` yazılır ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md): "Seçmezse posta duyurudur"): liste,
grup, Forms kaynağı, onay isteği ve kişinin `/single`'ı, takipli de takipsiz
de. Bayrak açıkken eski arayüzün takipsiz `/single`'ı bu yüzden toplu şeride
ve `duyuru@`'ya geçer.
Servis token'ıyla (Keycloak, core, Forms) gelen `/single` her zaman
`islem`'dir, alanları yok sayılır. Bayrak kapalıyken gönderilmiş onay isteği
(amaçsız) bayrak açıkken onaylanırsa `duyuru` + `club:duyuru` gider.
`POST /v1/notifications` amaç yazmaz (öncelik kuralı; toplu tür `duyuru`).

**Kuyruk.** Takipsiz `islem` tekil posta sistem şeridine, takipli `islem` ve
her `duyuru` tekil posta (takipsiz de) toplu şeride girer (takipte
şablon ve şerit fark etmez, ama bir kişinin takip isteyen tekil postası toplu
şeride girer; takipli `islem` yine `bilgi@`'dan çıkar); liste, grup, Forms ve
onaylı gönderim her zaman toplu şerittedir. Çıkış kaydı (`mail_unsubscribes`) yalnız `duyuru` akışına
uygulanır: işlem amaçlı Forms gönderiminin alıcısı çıkış yapmış olsa da alır.

**Raporda.** `GET /v1/mail_tasks`, `/{id}`, ana sayfanın son gönderimleri ve
Mail onayı istekleri (`GET /v1/mail_approvals`, `/{id}`) `purpose`,
`category`, `transactional_statement` ve `commercial_content_absent` döner;
bayraktan önceki ya da bayrak kapalıyken yazılmış gönderimde dördü de `null`'dur.
Gönderim yanıtı (`CreatedMailTask`) `purpose` ve `category` döner.

**Künye satırı.** Bayrak açıkken, `duyuru` akışındaki ve satırında çıkış
bağlantısı (`list_unsubscribe_url`) olan postanın HTML'inde ya da düz
metninde bağlantı yoksa, gönderim anında sona kısa bir satır eklenir
(`internal/mailer/footer.go`): HTML'de son `</body>`'den önce
`SKY LAB duyurularını almak istemiyorsan: <a href="…">Abonelikten çık</a>`,
düz metinde `SKY LAB duyurularını almak istemiyorsan: Abonelikten çık <…>`.
Her parça ayrı denetlenir; şablon `{{.UnsubscribeUrl}}`'yi kendisi yazıyorsa
eklenmez. Satır kuyruktaki satıra ve gönderilen içerik
ekranına yazılmaz, bağlantısı tıklama adresi almaz. Bağlantıyı bu bayrak
üretmez: `POST /v1/notifications`'ın `unsubscribe_url`'i ve
`SKYNOTIFY_BULK_PREFERENCE=on` iken her duyuru satırı ("Toplu postada tercih")
taşır.

**Göç** (`20261023100000`, yalnız ekleme): `mail_tasks` ve `mail_approvals`'a
`purpose`, `category`, `transactional_statement`, `commercial_content_absent`
(nullable), `NOT VALID` denetimlerle: amaç değeri, kategori biçimi, her alanın
kendi amacına ait olması ve (yalnız `mail_tasks`) listeye/gruba giden
gönderimin `islem` olmaması. Eski imaj bu sütunları okumaz, yazmaz.

**Geri dönüş.** `SKYNOTIFY_MAIL_PURPOSE=off` + yeniden dağıtım: amaç okunmaz,
kuyrukta bekleyen işlem amaçlı toplu satır da yeniden `duyuru@`'dan gider,
künye satırı eklenmez. İmajı geri almak da güvenlidir; sütunlar kalır.

## Tanıtım postası ve hesapsız liste alıcısı (`SKYNOTIFY_PROMOTIONAL`, `SKYNOTIFY_LIST_CONSENT`)

Dört tür `duyuru` postası yalnız
core'un rıza kaydında (`contact_consents`, core `docs/contact-consents.md`)
izni olan kişiye gider:

- **Tanıtım postası.** Asıl amacı bir mal ya da hizmetin tanıtımı olan posta
  (indirim kodu, şirket iş ilanı, satış, çekiliş): `duyuru` +
  `commercial_content_absent: false`. Kulübün kendi etkinliğinin duyurusu,
  ücretli olsa da, ve kısa sponsor teşekkürü ya da logo tanıtım değildir.
  Posta yalnız core'un `promotional` kitlesindeki adrese gider; o
  iznin `withdrawUrl`'i `List-Unsubscribe` başlığı ve künye satırı olur
  ("Tanıtım içerikli e-postaları almak istemiyorsan: İzni geri al"): tek tık
  tanıtım iznini kapatır. Şablon `{{.UnsubscribeUrl}}` yazıyorsa orada duyuru
  bağlantısı kalır.
- **Forms kaynağının yanıtlayanlarına duyuru** (bayrağa bağlı değildir, her
  zaman uygulanır; doğrudan ve onaylı gönderim). Ne kulüp üyesi (`member`)
  ne o yılın üyesi (`yearMember`) olan yanıtlayan, hesabı olsun olmasın,
  postayı yalnız duyuru rızası varsa alır; rıza "Hesapsız alıcıya duyuru"
  maddesindeki gibi sayılır. Hesabın kendi verdiği rıza kişiye aittir: core'un
  o hesaba ait olduğunu doğruladığı öteki adreslerde de geçer (örneğin forma
  yazılan okul adresi). Hesapsız verilmiş rıza yalnız verildiği adreste geçer.
  Aynı gönderimde rızanın kendi adresi de varsa posta oraya gider. Rızanın
  adresi duyuru akışından çıkmışsa kişinin öteki adreslerine de gitmez
  (`suppressed: unsubscribed`); kişi gönderimin türünü (kulübün ya
  da o ekibin) çıkıştan sonra Hesap Merkezi'nde kendisi açtıysa gider (core'un
  `turnedOnAt` alanı).
  Kulüp üyesinde ve yıl üyesinde rıza aranmaz, tercih kuralı geçerlidir
  ("Toplu postada tercih"); aidat kaydı olan ama hesabı olmayan adreste
  SkyNotify'ın kendi çıkış kaydı geçerlidir. Kimin hangisi olduğunu yalnız core söyler
  (`recipients/resolve` yanıtındaki `member` ve `yearMember`; tanımları core
  `docs/news-audience.md`, "Recipients"): yalnız açık `true` rızanın yerine
  geçer. Tanım core'da değişirse bu kuralın kapsamı da değişir; rızası
  aranmadan bu kapıdan geçen satırların iki sayısı da her turda loga yazılır.
  Bunlar giden posta sayısı değildir: tercih kuralı ve gönderim bütçesi sonra
  gelir, yeniden alınan satır yeniden sayılır. Belirsiz adres (birden
  çok hesabın) ikisi de sayılmaz. `club:duyuru`'yu kapatmış yıl üyesinin
  aidatı rızanın yerine geçmez. Yıl üyeliği yalnız bu kuralda ve bir
  sonrakinde sayılır: tanıtım postasında ve öteki `duyuru` postalarında hiçbir
  şeyi değiştirmez. Hesap şablonuyla gönderilen `duyuru` da bu kurala
  girer. Yanıtlayanlara `islem` gönderimi ve Forms'un kendi `forms.*`
  postaları girmez.
- **Form gönderiminden kişiye tek posta** (`duyuru`, tanıtım da; bayrağa bağlı
  değildir). core'un adresini bir hesaba eşlediği yanıtlayan, kaç adresiyle
  cevap verirse versin ve postayı hangi yolla alıyorsa alsın (kulüp ya da yıl
  üyeliği, hesabının rızası, adresin kendi rızası) aynı gönderimden bir posta
  alır; öteki adresleri `suppressed: same_person` ile atlanır. İlk alınan satır
  kazanır; aynı turda birden çok adres varsa önce rızanın kendi adresi, sonra
  kendi başına geçen adres, sonra alfabetik ilki. Yalnız hesabının rızasıyla
  geçen satır, rızanın kendi adresinin satırı daha sırada bekliyorsa onu bekler:
  o giderse atlanır, gidemezse kendisi gider. Karar satırda saklanır
  (`mail_queue.person_sub`): gönderim yarıda kesilip başka bir süreçte sürse,
  kişinin izni ya da adresleri arada değişse de ikinci adrese gitmez. İlk posta
  kalıcı hatayla düşse de öteki adres denenmez. Daha önce geri dönmüş
  (bastırılmış) adres kimseyi tutmaz, posta öteki adrese gider. Duyurudan çıkmak
  ise kişinindir: cevap vermediği bir adresinden bile çıkmışsa posta hiçbirine
  gitmez (`suppressed: unsubscribed`), sonradan kendisi açana dek. Hesabı olmayan ya da iki hesabın olan
  adresler ayrı kişilerdir; `islem` postası başvuru başına gider. core adresin
  kimin olduğunu söyleyene kadar rızası olan yanıtlayan da bekler.
- **Hesabını açmamış üyeye haber** (bayrağa bağlı değildir, her zaman
  uygulanır). [Haberden gönderimin](gonderim-kaynaklari.md#haberden-gönderim-post-v1news_sends-skynotify_news_send)
  hesabı bilinmeyen satırı, core adresin o yılın üyesine ait olduğunu
  (`yearMember`) söylüyorsa rıza aranmadan gider. Kayıt iptal edilmişse ya da
  yıl bitmişse yalnız duyuru rızasıyla gider. Adres posta kuyruktayken bir
  hesabın olduysa o hesabın tercihi geçerlidir: gönderimin kategorisini
  (`club:duyuru` ya da `club:haber`) kapattıysa, hesap kapalıysa ya da adres
  iki hesabınsa posta gitmez, önceden verilmiş rıza da bunu değiştirmez.
- **Hesapsız alıcıya duyuru** (`SKYNOTIFY_LIST_CONSENT=on`; bayrağın adı ilk
  kapsamı olan listeden kalır). Öteki her `duyuru` postasında (iç liste,
  kişiye tek posta, onaylı gönderim), core'un `recipients:resolve`'ünün
  hiçbir hesaba eşlemediği adres yalnız core'un `event_invitations`
  kitlesindeyse alır; kayıt `davet-v1` metniyle verilmişse (yalnız davet) ya
  da yenileme sorusu bekliyorsa (`renewalDue`) sayılmaz. Hesaplı alıcı
  tercih kuralıyla ("Toplu postada tercih") gider. Keycloak grubu üyeleri ve
  haber gönderiminin öteki alıcıları hesaptır; satırında hesap (`recipient_sub`)
  olan alıcı bu kurala girmez. [Bildirimin](notifications.md#post-v1notifications)
  hesapsız alıcısı da (üyelik yenileme postası) girmez: bildirim amaç
  bildirmez, core onu üyelik kaydındaki adrese yazar. Postası yine `duyuru`
  akışındadır; o akıştan çıkmış adrese gitmez. `islem` postası (servis hesabının
  `/v1/mail_tasks/single` postası, örneğin Forms'un `forms.*` onayları; Forms
  kaynağına ya da kişiye `islem`) ve gönderenin kendine deneme postası
  (`self_test`) ile [test postası](test-postasi.md) de girmez. Gönderen liste ya da grup postasının listenin
  kendi etkinliği ya da çalışmasıyla ilgili olduğunu beyan ettiyse
  (`own_event_statement: true`) rıza aranmaz: posta
  bütün liste alıcılarına, yine duyuru akışında ve çıkış bağlantısıyla
  gider; beyan gönderim kaydında kalır.

**Ne zaman.** Dağıtıcı toplu satırları alırken, aynı işlemde, çıkış kaydından
sonra ve gönderim bütçesi saymadan önce, her turda karar verir. core'a ne
işlemin içinde ne bütçe kilidi altında sorulur: karar
süreç içi önbellekten verilir (kitle ve hesap eşlemesi 60 saniye; geri alınan
izin en çok bu kadar geç sayılır), bilinmeyen şey işlemden sonra arka planda,
en çok 5 saniyede core'dan okunur; dağıtıcı beklemez. Sistem şeridinin
satırları (giriş kodları) toplu şerit alınmadan önce işçilere verilir.

<a id="birlikte-sormak"></a>**Birlikte sormak.** Bekleyen satır sıranın arkasına düşer, cevap 60 saniye
yaşar. Yalnız turda alınan birkaç satır sorulsaydı sırası bir dakikadan uzun
süren gönderimde her satır döndüğünde cevabı eskimiş olurdu ve gönderim hiç
bitmezdi. Bu yüzden core'a, bekleyen satırlarla birlikte aynı kategoride
sıradaki satırlardan son 30 saniyede sorulmamış olanlar da sorulur: kategori
başına bir istek, en çok 1000 alıcı, hangi gönderimden olurlarsa olsunlar.
Dakikası dolan cevaplar da böyle toplu tazelenir. Ekibin form duyurusunda
yanıtlayan, `club:duyuru` ile birlikte ekibin kendi kategorisinde de sorulur.
core bu kadarını yetiştiremezse sonraki sorular küçülür (1000, 250, 62, 15, 10),
cevap verdikçe yeniden büyür. Büyüyen soru yine cevapsız kalırsa core'un son
yetiştirdiği boya dönülür ve beş tur o boy geçilmez. Soru kırpılırken önce
sıradakiler, sonra bekleyenler atılır; çıkmış adresler en son atılır, çünkü
kimin oldukları bilinmeden o akışın hiçbir satırı gitmez.

| Sonuç | |
|---|---|
| `suppressed: no_promotional_consent` | tanıtım izni yok: `failed`, atlanmış sayılır |
| `suppressed: no_announcement_consent` | hesapsız adres (haberde: artık yıl üyesinin olmayan adres) ya da kulüp üyesi de yıl üyesi de olmayan yanıtlayan, duyuru rızası yok: `failed`, atlanmış sayılır |
| `suppressed: same_person` | form gönderimi aynı kişiye öteki adresinden gidiyor: `failed`, atlanmış sayılır |
| `preference: opted_out`, `preference: inactive`, `preference: ambiguous` | haberde: adres artık bir hesabın ve core o hesaba bu kategoride gönderilemeyeceğini söylüyor: `failed`, atlanmış sayılır |
| bekler | cevap henüz bilinmiyor: satır `pending`'e döner, deneme ve bütçe sayılmaz; okuma sürerken 1 saniye, core cevap vermiyorken beklediği süreye göre 1, 2, 5, 10, en çok 15 dakika sonra yeniden alınır |
| `consent: unavailable` | satır, core'un ilk hatasından beri 48 saattir bekliyor ve core hâlâ başarısız (devre kesici açık): `failed`, belirsiz (atlanmış sayılmaz). Daha önce bütçe ya da duraklatma yüzünden beklediği süre sayılmaz; core cevap verince süre sıfırlanır; süreç yeniden başlayınca ya da son hatanın üstünden 30 dakikadan uzun süre hiç soru sorulmadıysa baştan sayılır. core sağlamken eski satır da sorulur, kapanmaz. core hesabı tanıyıp `member` alanını hiç dönmüyorsa (eski core) rızası olmayan yanıtlayan da böyle bekler ve kuyruğa alındıktan 48 saat sonra böyle kapanır. `yearMember` alanı yoksa kimse beklemez: o core'a göre yıl üyesi yoktur |

**core kapalıysa** bilinmeyen rıza yok sayılmaz: satır bekler, gönderilmez
(kapalı yönde). core başarısız olunca 30 saniye sorulmaz (devre kesici).
Listedeki hesaplı üye core yüzünden düşürülmez; rızası önbellekte görünen
misafir yine alır. Hesap eşlemesi `club:duyuru` ile sorulur: eşleme
kategoriye bağlı değildir, sonradan silinmiş bir ekip soruyu bozmaz. Yalnız
haberin hesabı bilinmeyen satırı kendi kategorisiyle sorulur, çünkü tercihe de
bakılır; core cevap verene kadar bekler, rızası olsa da.
Tanıtım kuralı bayraktan ve şablondan bağımsız her zaman uygulanır: bayrak
açıkken kuyruğa girmiş tanıtım postası bayrak kapatılınca herkese gitmez,
hesap şablonuyla (`keycloak.*`, `account.*`) gönderilen tanıtım da izin arar.
`textVersion`'ı boş kayıt duyuru rızası sayılmaz. Yanıtlayan kuralı da her
zaman uygulanır: `CORE_URL` yokken Forms kaynağına `duyuru` bekler, gönderilmez.

| Değişken | |
|---|---|
| `SKYNOTIFY_PROMOTIONAL` | `off` (ya da boş, varsayılan): `commercial_content_absent: false` reddedilir. `on`: `duyuru`'da kabul edilir; `GET /v1/mail_tasks/tracking-mode` `promotional_available: true` döner |
| `SKYNOTIFY_LIST_CONSENT` | `off` (ya da boş, varsayılan): hesapsız alıcıda rıza aranmaz, `own_event_statement` yok sayılır. `on`: hesapsız alıcıya her `duyuru`da (liste, kişiye tek posta, onaylı gönderim) duyuru rızası aranır, beyanlı liste ya da grup postası hariç; Forms kaynağının kuralı iki değerde de geçerlidir; `islem` etkilenmez; `tracking-mode` `list_consent_available: true` döner |

Başka değer açılışı durdurur; ikisinden biri `on` iken `CORE_URL` gerekir.
`SKYNOTIFY_PROMOTIONAL=on` ayrıca `SKYNOTIFY_MAIL_PURPOSE=on`,
`SKYNOTIFY_LIST_UNSUBSCRIBE=on` ve kapalı olmayan bir duyuru şeridi
(`SKYNOTIFY_SEND_DUYURU=graph|xoauth2`) ister: tanıtım postası izni geri alma
bağlantısını hem künyede hem tek tık başlığında taşımalıdır. Biri eksikse
açılış durur (yarım yapılandırmayla "tanıtım açık" denmez).
`SKYNOTIFY_LIST_CONSENT=on` da `SKYNOTIFY_MAIL_PURPOSE=on` ister: amaç yokken
"listenin kendi etkinliği" beyanı verilemez ve kapı her misafir postasını
tutardı. Hesap şablonuyla (`keycloak.*`, `account.*`) tanıtım gönderimi
`400 mail_task.promotional_account_template` döner: hesap postası ne tek tık
başlığını ne künye satırını taşır.
Açılış logu `promotional`, `list_consent` ve `core` alanlarını yazar.

**core sözleşmesi.** SkyNotify'ın servis hesabı token'ıyla:
`GET /v1/consents/audience?purpose=promotional|event_invitations` (core
istemcisi rolü `consent:audience:read`; sayfa 1000) ve
`POST /v1/audiences/recipients/resolve` (rol `audience:read`;
tur başına en çok 1000 adres). Rıza kaydı core'da `CONTACT_CONSENT_KEY` ile
açılır; anahtar yokken kitle `503` döner. Bu yüzden production'da iki bayrak
da rıza kaydı açılana (data-lifecycle 10) kadar kapalı kalır.

**Açılış sırası.** core rıza kaydı canlı + SkyNotify servis hesabına iki rol →
`SKYNOTIFY_PROMOTIONAL=on` → arayüz (skynotify-frontend: "Bu posta tanıtım
içeriyor" seçimi) → `SKYNOTIFY_LIST_CONSENT=on`. Geri dönüş: bayrak `off` +
yeniden dağıtım; kuyruktaki tanıtım postası yine yalnız izinliye gider.

## Toplu postada tercih (`SKYNOTIFY_BULK_PREFERENCE`)

Hesabı olan alıcıya gönderilip gönderilmeyeceğine gönderim anında core'daki
tercih karar verir ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md); `internal/mailer/preference_gate.go`). Bayrak açıkken panelin her `duyuru`
gönderimi (liste, Keycloak grubu, Forms yanıtlayanları, kişiye `duyuru`, onaylı
gönderim) gönderim anında core'daki tercihe uyar ve her postası tek tık çıkış
bağlantısı taşır. Tek kontrol noktası SkyNotify'dadır: kuyruğa alma ve dağıtıcı.

**Kuyruğa alırken.** Gönderimin veritabanı işlemi başlamadan önce (Mail
onayında onay anında, isteğin kilidinden önce; sunulduğu an değil) core'a
`POST /v1/audiences/recipients/resolve` ile sorulur: gönderimin
kategorisiyle, en çok 1000'lik sayfalarla, `sub` biliniyorsa (Keycloak grubu
üyeleri) `sub`, yoksa adres. Sayfa başına 10 saniye, gönderim başına toplam 30
saniye. SkyNotify core'u işlem ya da kilit tutarken beklemez.

| core'un cevabı | Satır |
|---|---|
| `allowed` | kişinin core bağlantısı `list_unsubscribe_url` olur, `preference_checked_at` yazılır |
| `allowed: false` | `failed`, deneme 0, `error = preference: opted_out`, `preference: inactive` ya da `preference: ambiguous`; atlanmış sayılır (`mail_task_status()` gönderimi "Başarısız" yapmaz) |
| `matched: false` | SkyNotify'ın kendi bağlantısı (`/u/…`, "Tek tık çıkış ucu"); `preference_checked_at` boş |

- **core yanıt vermezse** (zaman aşımı, `5xx`, sözleşme dışı cevap) hiçbir şey
  yazılmaz: `503 mail_task.preference_unavailable`, `Retry-After: 30`. Onay
  ucu da `503` döner, istek olduğu gibi bekler. Bu fail closed'dır ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)).
- **Bilinmeyen ekip.** core'un `400 recipients_resolve_category_unknown`'ı
  `400 mail_task.category_unknown` olur.
- **İç liste.** Listenin adresleri işlemden önce okunur ve sorulur; işlem listeyi
  yeniden okur. Arada eklenen adres sorulmamış olur: bağlantısız kalır ve
  güvenlik ağı onu göndermez.
- SkyNotify'ın çıkış kaydı ve bastırma listesi bugünkü gibi ayrıca uygulanır.
- Bildirimler (`POST /v1/notifications`) kuyruğa alırken sorulmaz: bağlantıyı
  core verir. Türü kulüp duyurusuysa (`club.duyuru`: üyelik yenileme postası)
  hesaplı satırı giderken `club:duyuru` ile yeniden sorulur.

**Her dağıtım turunda.** Dağıtıcı toplu satırları alırken, aynı işlemde,
çıkış kaydından ve rıza kapısından sonra, gönderim bütçesi saymadan önce,
core'un hüküm verdiği satırları (`preference_checked_at` dolu) ve kişisini
bilen satırları (`recipient_sub` dolu; haberden gönderimin core kitlesinden
gelen satırları da) kategorisiyle yeniden karara bağlar. Eşik yok: her tur karar verir. Karar süreç içi önbellekten verilir
(hüküm en çok 60 saniye eski); bilinmeyen hüküm işlemden sonra arka planda,
sıradaki satırlarla [birlikte](#birlikte-sormak), kategori başına tek istekle,
en çok 5 saniyede sorulur ve satır bekler (rıza kapısının kalıbı). Kuyruğa alırken alınan hüküm ilk turlarda kullanılır.

| Sonuç | |
|---|---|
| hâlâ `allowed` | gider; `preference_checked_at` turun hükmüyle güncellenir |
| artık `allowed: false` | `failed`, `preference: <neden>`, gönderilmez |
| bekler | hüküm henüz yok ya da core yanıt vermiyor: `pending`'e döner, deneme ve bütçe sayılmaz; core başarısızken (30 sn devre kesici) yaşına göre 1–15 dakika sonra |
| `preference: unavailable` | satır, core'un ilk hatasından beri 48 saattir bekliyor ve core hâlâ başarısız: `failed`, belirsiz (atlanmış sayılmaz) |
| `preference: category_unknown` | ekip kuyruğa alındıktan sonra silinmiş: `failed` (atlanmış sayılmaz) |

Hesapsız satır (SkyNotify bağlantılı) core'u beklemez. Tur başına bir log
satırı yazılır (`"event":"bulk_preference_recheck"`, `asked`, `took`, `ok`);
SkyNotify'da metrik ucu yok, `skynotify_bulk_preference_recheck_seconds` metrik
ucu geldiğinde eklenir.

**Güvenlik ağı.** Bayrak açıkken dağıtıcı `duyuru` şeridindeki bir satırı
`list_unsubscribe_url` olmadan göndermez: `failed`, `error =
unsubscribe_missing` (atlanmış sayılmaz). Bayrak açılmadan önce kuyruğa girmiş
bağlantısız duyuru satırı da böyle düşer: bayrak kuyruk boşken açılır.
Zorunlu bildirim türünün satırı (bilet, sertifika) bağlantı taşıyamaz, bu
kurala girmez. Gönderenin yalnız kendi doğrulanmış adresine giden deneme postası
(`mail_tasks.self_test`; haberden gönderimin deneme postası, List-Unsubscribe
taşımaz) ne sorulur ne bu kurala girer: kimseye ulaşmaz. [Test
postası](test-postasi.md) (`mail_tasks.test_send`) sorulur ama bağlantı
aranmaz: List-Unsubscribe'ı hiç yoktur. Toplu
şeritli isteğe bağlı bildirim türünde e-postası gidecek alıcının
`unsubscribe_url`'i yoksa `400 notification.unsubscribe_url_required`.

**Servis token'ı.** Servisin `/single`'ı her zaman `islem`'dir ve sorulmaz:
bir servis duyuru niteliğindeki postayı `/single`
döngüsüyle gönderirse tercih ve çıkış kaydı atlanır. Bugün Forms'un toplu
gönderimi kişi token'ıyla Forms kaynağından, core'unki `/v1/notifications`'tan
gider.

**Rapor.** `GET /v1/mail_tasks` ve `/{id}` `recipient_counts`'ta `opted_out`,
`unsubscribed` (SkyNotify'ın çıkış kaydı), `inactive` ve `ambiguous` döner;
hepsi `failed` içindedir, `unsubscribed` `suppressed` içinde de.
`GET /v1/mail_tasks/{id}/queue` satırın `error`'unda nedeni döner. Loglarda
adres ve `sub` yok, yalnız sayılar.

| Değişken | |
|---|---|
| `SKYNOTIFY_BULK_PREFERENCE` | `off` (ya da boş, varsayılan): hiçbir şey sorulmaz, bugünkü gibi. `on`: yukarıdaki her şey |

Başka değer açılışı durdurur. `on` şunları ister, eksikse açılış durur:
`SKYNOTIFY_MAIL_PURPOSE=on`, `SKYNOTIFY_LIST_UNSUBSCRIBE=on`, kapalı olmayan duyuru
şeridi, `SKYNOTIFY_UNSUBSCRIBE_LINK=on` ve halkada bir anahtar, `CORE_URL`
(takibin kullandığı iç adres). Açılış logu `bulk_preference` alanını yazar.
SkyNotify'ın servis hesabında core'un `audience:read` rolü zaten var.

**Göç** (`20261025200000`, yalnız ekleme): `mail_queue.preference_checked_at`
(nullable), `mail_tasks.self_test` (`NOT NULL DEFAULT false`, yeniden yazmaz)
ve `mail_task_status()`'ın üç `preference:` nedenini atlanmış sayması. Eski imaj sütunu okumaz, yazmaz.

**Geri dönüş.** `SKYNOTIFY_BULK_PREFERENCE=off` + yeniden dağıtım: core'a
sorulmaz, bağlantısız satır başlıksız gider; çıkış kaydı uygulanmaya devam
eder. İmajı geri almak da güvenlidir; sütun kalır.

## Tek tık çıkış ucu (`SKYNOTIFY_UNSUBSCRIBE_LINK`, `mail_unsubscribes`)

Hesabı olmayan adresin duyuru akışından çıktığı yer ([ADR 0072](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0072-every-bulk-mail-honours-the-central-preference-and-skymail-keeps-a-per-stream-block-list.md)). Postmark'ın broadcast stream suppression'ı gibi:
kayıt **akış başınadır** ve yalnız `duyuru` akışını durdurur; tercih değildir,
kategori ya da ekip taşımaz. Kimliği olan kişinin tercihi core'dadır ve
SkyNotify'a kopyalanmaz. Satırlara bağlantıyı koymak ve core'a sormak
"Toplu postada tercih"in işidir; bu bölüm kaydı, ucu ve bağlantının üreticisini anlatır
(`unsubscribe.Config.Link`).

**Kayıt.** `mail_unsubscribes`: küçük harfli adres, `stream` (`duyuru`),
`source` (`link`), `created_at`, opak `id`; anahtar `(address, stream)`.
`mail_suppressions`'ın kardeşidir, ona sütun eklenmez: eski imaj
`mail_suppressions`'ın her satırını bounce sayar ve çıkmış adrese Forms onayı
dahil her postayı durdururdu; yeni tabloyu hiç okumaz (göç testi bunu eski
imajın sorgularıyla kanıtlar). Kendiliğinden düşme yoktur: kişi yeniden abone
olana, panel kişinin isteğiyle geri alana ya da hesap silinene kadar durur.
Yeniden çıkan adresin `created_at`'i son çıkışın zamanıdır.

**Son söz.** Kişinin hesabında yaptığı daha yeni seçim kaydı geçer: core alıcının
yanında, kişinin gönderimin kategorisini Hesap Merkezi'nde kendisinin açtığı
zamanı verir (`turnedOnAt`; haberde kitlenin, öteki duyurularda
`recipients/resolve`'un cevabında). Kayıt bundan eskiyse posta ve gelen kutusu
öğesi gider. Kural her duyuru gönderiminde aynıdır ve tek yerdedir
(`unsubscribe.Closed`): haber, liste, form, Keycloak grubu, ekip postası, tek kişi
ve deneme postası. Yalnız açtığı kategori için geçerlidir, kayıt silinmez;
hesap açmak, varsayılan değer ya da üstteki ekibin seçimi sayılmaz. Alıcının
adresi her zaman doğrulanmıştır. Sonradan yeniden çıkarsa (eski postanın
bağlantısından da, tek tıkla da) `created_at` yenilenir ve kayıt yine geçerlidir.
Alanı vermeyen core'da, core'a sorulmayan alıcıda (`SKYNOTIFY_BULK_PREFERENCE`
kapalıyken) ve hesabı olmayan adreste kayıt her zaman geçerlidir. Bounce kaydı buna bakmaz.
Hesap Merkezi'nin anahtarı da bunu gösterir: core kaydın zamanını
`POST /v1/news_sends/address-closure` ile sorar, kişi sonradan açmadıysa anahtar
kapalı görünür ([Kapalı adres](gonderim-kaynaklari.md)).

**Kapatma kişinindir.** Kişinin doğrulanmış adreslerinden herhangi biri
duyurudan çıktıysa hiçbir adresine duyuru ya da haber gitmez, ta ki o türü
Hesap Merkezi'nde kendisi açana kadar. Hangi postadan çıktığı ve o sırada
hesabı olup olmadığı fark etmez. Örnek: Ayşe'nin hesabı yokken okul adresine
bir liste duyurusu gitti, ondan çıktı, sonra Gmail'iyle hesap açtı; okul
adresini hesabına ekleyince Gmail'ine de gitmez. Kural tek işlevdir
(`unsubscribe.PeopleWhoClosed`): haber, liste, grup, ekip postası, form, tek
kişi ve deneme postası, bir de kulüp duyurusu olan bildirim ona bakar, Hesap Merkezi'nin anahtarı da bunu gösterir.

- Adreslerin şimdi kimin olduğunu core söyler (`recipients/resolve`). İki
  hesabın doğruladığı adres kimsenin sayılmaz: yalnız o adres kapalıdır.
- Kapalı adreslerin hepsi sorulur; bir istek 1000 adres taşır. Kuyruğa
  alırken alıcılarla aynı soruda ve işlemden önce (toplam en çok 30 saniye),
  haberde ayrı soruda (toplam en çok 30 saniye), dağıtıcıda tür başına en çok
  dakikada bir, işlemden sonra ve arka planda (tur başına 5 saniye). core cevap
  vermezse gönderim kuyruğa girmez (503), kuyruktaki satır bekler.
- Kulüp duyurusu olan bildirimde (`club.duyuru`) core kişinin adreslerini
  istekte verir (`account_addresses`), kuyruğa alırken ayrıca sorulmaz;
  giderken yeniden bakılır. Öteki isteğe bağlı bildirimlerin kendi kategorisi
  vardır: istekte `account_addresses` varsa kuyruğa alırken yine hepsine
  bakılır, giderken yalnız postanın gittiği adresin kaydına.
- `SKYNOTIFY_BULK_PREFERENCE=off` iken haber ve form dışındaki gönderimde core'a
  sorulmaz; yalnız postanın gittiği adresin kaydı geçerlidir.
- Sınır: kuyruğa alınırken hesabı olmayan adres giderken yeniden sorulmaz,
  yoksa hesapsız herkesin postası core'u beklerdi. Adres kuyrukta beklerken
  birinin hesabına eklenir ve o kişi başka bir adresinden çıkmış olursa bu tek
  posta gider.

**Uygulama.** Kayıt bayraktan bağımsız her zaman uygulanır: bayrağı kapatmak
çıkmış adrese posta göndermez.
- **Kuyruğa alırken**: gönderen şeridi `duyuru` olan gönderimde (`LaneOf`:
  `SKYNOTIFY_MAIL_PURPOSE=on` iken amaç, kapalıyken öncelik) kayıttaki alıcı `failed` yazılır,
  `error = suppressed: unsubscribed`, deneme 0; relay'e ve bütçeye gitmez.
  Bounce gibi atlanmış sayılır, gönderimi "Başarısız" yapmaz
  (`mail_task_status()`).
- **Göndermeden hemen önce**: dağıtıcı bulk satırlarını aldığı işlemde kaydı
  yeniden okur (alınan satırlar üzerinde tek indeksli sorgu); kuyruğa
  alındıktan sonra çıkan adresin satırı aynı hatayla `failed` olur, gönderilmez
  ve bütçeye sayılmaz. core'a sorulmuş hesaplı satırda karar tercihle birlikte
  yeniden verilir: kişinin adreslerinin kaydı, core'un o anki açma zamanı ve
  adresin o anki hesabıyla. Seçimini geri alan ya da bu arada öteki adresinden
  çıkan kişiye bekleyen posta gitmez.
- `hesap` (hesap postaları, liste olarak gönderilse de) ve `bilgi` (Forms
  onayı, bildirimler) kayda bakmaz. Bounce kuralları değişmez: iki kayıt
  birden olan adreste ikisi de geçerlidir.

**Uç.** `GET|HEAD|POST /u/{belirteç}`, herkese açık kökte
(`https://api.yildizskylab.com/api/skynotify/u/…`), `/t/` ile aynı katman
(OpenAPI: [unsubscribe-public.openapi.yaml](unsubscribe-public.openapi.yaml)).
- `GET` hiçbir şey yazmaz (tarayıcılar ve posta tarayıcıları açar): "Bu adres
  SKY LAB duyuru postalarından çıkarılsın mı?", maskeli adres (`a…@example.com`),
  tek düğme; kayıt varsa "Daha önce çıktın", "Duyurulardan çık" (kaydın zamanını
  yeniler) ve "Yeniden abone ol". Hesap Merkezi'nin
  iletişim tercihleri bağlantısı (`SKYNOTIFY_UNSUBSCRIBE_ACCOUNT_URL`, varsayılan
  `https://my.yildizskylab.com/communication-preferences`).
- `POST` gövdesi `List-Unsubscribe=One-Click` (form-encoded ya da multipart):
  kaydı yazar (`source = link`), `200 ok`. Sayfa düğmesi `eylem=cikis` ile
  aynısını yapar; `eylem=geri` kaydı siler ve
  `mail_unsubscribe_reactivations`'a `actor = recipient` yazar (adres yok).
  Alanın adı `eylem`'dir, `islem` akış adıyla karışmasın diye. Tekrar
  edilebilir: ikinci POST aynı sonucu verir. Başka gövde `400`.
- Değiştirilmiş, kesilmiş belirteç ya da halkada olmayan sürüm `400` ("Bağlantı
  geçersiz"; tek tıkta `invalid link`). Halka boşsa `503`. Bayrak `off` iken
  `/u/` `404`; başka yöntem `405`, başka yol `404`.
- Çerez, oturum, yönlendirme yok. Her yanıt `Cache-Control: no-store`,
  `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`,
  `X-Content-Type-Options: nosniff`, betiksiz CSP.
- İstemci adresi başına dakikada 120 GET ve 600 POST, yalnız bellekte (`429`,
  `Retry-After: 60`); IP yazılmaz.
- Log istek başına tek satırdır: yöntem ve sonuç. Yol, belirteç, adres ve IP
  yazılmaz; `/u` önekinin tamamı genel hata işleyicisine (yolu yazar) hiç
  ulaşmaz. Kenarın erişim logu `/api/skynotify/u/` yolunu tutmamalıdır.

**Belirteç ve anahtar halkası.** Belirteç sürüm baytı (anahtar kimliği), 24
baytlık rastgele nonce ve XChaCha20-Poly1305 ile şifrelenmiş (akış etiketi,
normalize adres)'tir, unpadded base64url; sürüm ek veriye bağlıdır. Adres
URL'de açık durmaz. Süresizdir ve satıra bağlı değildir: saklama süreleri
bağlantıyı bozmaz. Yeni belirteç geçerli sürümle mühürlenir; eski sürümler
yalnız açmada kullanılır. Halka tam olarak tanımlı `V<n>` değişkenleridir.

Döndürme (core'unkiyle aynı):
- **Planlı döndürme:** yeni `V<n>` eklenir ve `CURRENT` ona çekilir. Eski sürüm
  açmada **süresiz** kalır, eski postaların bağlantıları çalışmaya devam eder.
- **Sızıntı:** sızan sürümün değişkeni **hemen** kaldırılır, yeni sürüm
  `CURRENT` olur ve deploy edilir. O sürümle giden bağlantılar artık açılmaz:
  sayfa `400` "Bağlantı artık geçerli değil" der ve kişiyi Hesap Merkezi'nin
  iletişim tercihlerine yollar; tek tık `invalid link` alır.
- Bir sürüm numarası başka bir anahtara verilmez.

| Değişken | |
|---|---|
| `SKYNOTIFY_UNSUBSCRIBE_LINK` | `off` (ya da boş, varsayılan): `/u/` `404`, üretici bağlantı vermez, kayıt yine uygulanır. `on`: uç açık. Başka değer açılışı durdurur |
| `SKYNOTIFY_UNSUBSCRIBE_BASE_URL` | `/u/`'nun herkese açık kökü, `https` (ör. `https://api.yildizskylab.com/api/skynotify`); `on` bunu ister |
| `SKYNOTIFY_UNSUBSCRIBE_ACCOUNT_URL` | sayfanın Hesap Merkezi bağlantısı (isteğe bağlı) |
| `SKYNOTIFY_UNSUBSCRIBE_KEY_CURRENT` | yeni bağlantının sürümü (1–255) |
| `SKYNOTIFY_UNSUBSCRIBE_KEY_V<n>` | `n` sürümünün anahtarı: 32 rastgele bayt, base64 ya da base64url; her biri ayrı OpenBao referansı ([ADR 0049](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0049-secrets-live-in-openbao-and-services-hold-references.md)) |

Anahtar varken `CURRENT` yoksa, `CURRENT` var olmayan bir sürümü gösteriyorsa
(ör. sızıntıda kaldırılan sürüm), anahtar 32 bayt
değilse ya da iki sürüm aynı anahtarı tutuyorsa açılış durur; hata yalnız
değişkenin adını yazar. `on` ve boş halka hata değildir: uç `503` döner,
açılış logu uyarır (`key_current`, `key_versions`; anahtar hiç yazılmaz).
`SKYNOTIFY_BULK_PREFERENCE` açılışta halkayı zorunlu tutar.

**Panel.** `POST /v1/suppressions/{id}/reactivate`, gövde `{"reason": "…"}`:
kişinin çıkışını yalnız kişi isteyince ya da bir hata olunca geri alır.
- Yalnız `skynotify:unsubscribes:reactivate` (`skynotify` istemci rolü, gruba
  verilir). Rol yoksa `403`; canlıda rol verilene kadar
  kimseye açık değildir.
- Gerekçe zorunlu: 10–500 karakter yazdırılabilir metin, satır sonu yok
  (`400 suppression.reason_required`). Adres içeremez: `@` geçen ya da satırın
  adresini içeren gerekçe `400 suppression.reason_has_address`.
- Bounce satırında `409 suppression.use_delete`; yoksa `404`.
- Başarıda `204`; `mail_unsubscribe_reactivations`'a `actor = operator`, kim
  (`actor_sub`), ne zaman, gerekçe, kaydın akışı, kaynağı ve ilk tarihi yazılır;
  adres yazılmaz. Hesap silme `actor_sub`'ı Silinmiş kullanıcı yapar, kişiyi
  adlandıran gerekçeyi `[silindi]` yapar.
- Geri alma kaydı (kişinin kendi geri alması da) yazılmasından 3 yıl sonra
  içerik süpürücüsünce silinir (süre sabit, env yok).
- `GET /v1/suppressions/reactivations?_start=&_end=` aynı rolle geri almaları
  en yeni önce döner (`X-Total-Count`).

**Hesap silme.** Kişinin adreslerinin çıkış kayıtları silinir, sayaç
`unsubscribes_deleted` ([`docs/data-lifecycle.md`](data-lifecycle.md)).

**Geri alma (rollback).** Önce bayrakla yapılır: `off` kaydı korur ve
uygulamaya devam eder. Eski imaj kaydı bilmez: imaj geri alınırsa o süre
çıkmış adreslere duyuru gidebilir, bu yüzden o süre panelden duyuru
gönderilmez. Göçün `down`'ı iki tabloyu siler ve bütün çıkışları kaybettirir:
production'da **kullanılmaz**.
