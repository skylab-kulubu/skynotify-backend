# Veritabanı migration'ları

SkyNotify migration dosyalarını uygulama binary'sine gömer. Otomatik uygulama,
geriye dönük uyumlu bir rollout için varsayılan olarak kapalıdır.

## Kısaca

Uygulama bekleyen migration'ları servis trafiğe açılmadan önce çalıştırabilir.
Aynı anda açılan görevler sırayla migrate eder: biri bitirene dek ötekiler
bekler (en çok 5 dakika), sonra yapacak iş bulmaz. Mevcut sürümlendirilmemiş
kurulumun güvenli baseline işlemi, expand/contract kuralı ve gerekli
environment değerleri için aşağıdaki bölümlere bakın.

## Yeni veya sürümlendirilmiş veritabanı

```env
DATABASE_MIGRATIONS_MODE=apply
```

Boş bir veritabanında uygulama tüm migration'ları sırayla uygular. Daha önce bu
çalıştırıcı tarafından sürümlendirilmiş bir veritabanında yalnızca bekleyen
migration'lar uygulanır. Migration başarısız veya kirli kalırsa servis başlamaz.
Veritabanı imajdan yeniyse (eski imaja geri dönüş) hiçbir şey uygulanmaz:
aşağıdaki "Eski imaja geri dönüş" bölümü.

## Göç numarası

Veritabanı yalnız son sürümün numarasını tutar. Son göçü çalıştırmış bir
veritabanında daha küçük numaralı göç sessizce atlanır. Bu yüzden PR'daki her
yeni göçün numarası hedef daldaki son göçten büyük olmalıdır
([`scripts/migration-order`](../scripts/migration-order)); küçükse dosyalar
yeniden adlandırılır. Üst üste PR'da hedef dal, PR'ın kendi taban dalıdır.
Denetim zorunlu `gate` denetiminin içindedir: kırmızıysa PR birleştirilemez.

## Aynı anda açılan görevler

Bir görev, sürümü okumadan önceden işi bitene dek oturum düzeyinde bir advisory
lock tutar: `pg_try_advisory_lock(hashtextextended('skynotify-backend migrations', 0))`
(`migrations.LockName`). Aynı anda açılan öbür görevler (ölçekleme, iki kopya,
start-first deploy'un yeni görevi) kilidi 500 ms'de bir yeniden ister, en çok
5 dakika (`migrations.LockWait`) bekler, sonra sürümü temiz bulup yapacak iş
bulmaz. Eskiden göç sürerken açılan görev golang-migrate'in uygulama boyunca
koyduğu `dirty` işaretini ya da öbürünün doldurduğu boş veritabanını görüp
`log.Fatal` ile çıkıyordu (yeniden başlama döngüsü). Gerçekten yarıda kalmış
bir migration (süreci ölmüş, sürüm hâlâ `dirty`) eskisi gibi servisi durdurur:
aşağıdaki "Kirli (dirty) sürüm" bölümü. Bekleme sırasında gelen durdurma
sinyali beklemeyi bitirir; kilidi almış bir görevin migration'ı sinyalle
yarıda kesilmez. 5 dakikayı aşan bir migration'da bekleyen görev başarısız
olur ve yeniden başlar; böyle bir yayında Swarm health check'inin
`StartPeriod`'u da büyütülmelidir (`docs/health-and-shutdown.md`).

Deploy'dan önce tek seferlik iş: aşağıdaki "Göç işi" bölümü.

## Göç işi (`skynotify-backend migrate`)

Aynı imajın `skynotify-backend migrate` komutu yalnız göçleri uygular ve
çıkar: port açmaz, işçi ya da tüketici başlatmaz, ayar olarak yalnız
veritabanı adreslerini ve `DATABASE_MIGRATIONS_BASELINE_VERSION`'ı okur.
Yayın hattı onu deploy'dan önce tek seferlik bir kapta koşar ([ADR 0050](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0050-secrets-rotate-nightly-and-database-logins-alternate.md),
[ADR 0105](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0105-production-changes-go-through-an-approved-github-pipeline-and-a-pull-agent-applies-them-on-the-server.md)).

- **Adres:** `DATABASE_MIGRATIONS_URL` (şemanın sahibi rol; yalnız göç işinin
  ortamında), yoksa `DATABASE_URL`.
- **Kilit ve kurallar** sunucununkiyle aynı: aynı advisory lock ve 5 dakikalık
  bekleme, her dosyanın kendi `lock_timeout`'u, kirli sürüm durdurur, daha
  yeni şemada eski imaj hiçbir şey uygulamaz (`"ahead":true`).
- **Çıkış:** 0 uygulandı ya da yapacak iş yok; 1 göç başarısız; 2 kullanım ya
  da ayar hatası.
- **Rapor:** stdout'un son satırı bir JSON nesnesidir:
  `{"event":"migrations","ok":true,"from":…,"to":…,"latest":…,"applied":[…],"ahead":false,…}`
  (günlük satırının `time`, `level`, `msg`, `service` alanlarıyla); hatada
  `"ok":false` ve `"error"`. `from` kilitten önce okunur. Sürümsüz bir
  veritabanı taban sürümle devralınırken `from` `0`'dır ve `applied` taban
  sürüme kadar yalnız kaydedilen (koşmayan) sürümleri de sayar.
- **Başarısızlık:** 0 dışındaki her çıkış (sinyalle ölüm dahil) ya da
  `"ok":true` taşıyan rapor satırının olmaması.

Bu düzende servis `DATABASE_MIGRATIONS_MODE=off` ile ve yalnız okur/yazar
rolüyle açılır; `off` iken açılışta veritabanına göç için hiç bağlanmaz.
Servis bu düzene geçene dek `apply` sürer.

## Expand, sonra contract

Dokploy start-first deploy eder: eski görev, yeni görev migrate edip açılırken
yeni şemayla çalışmaya devam eder. Bu yüzden her migration bir önceki sürümü
çalışır bırakmalıdır:

- **expand** (bu sürüm): tablo, nullable sütun, varsayılanlı sütun, indeks
  (büyük tabloda `CONCURRENTLY`; çok ifadeli bir dosya tek örtük işlemde
  koştuğu için kendi dosyasında tek ifade olarak), yeni kısıt önce
  `NOT VALID`;
- **contract** (sonraki bir sürüm, çalışan hiçbir kod okumadığında): sütun ya
  da tablo düşürme veya yeniden adlandırma, `NOT NULL` yapma, kısıtı
  doğrulama (`VALIDATE CONSTRAINT`).

Yeniden adlandırma bir expand (yeni sütunu ekle, ikisine de yaz) ve sonraki
bir contract'tır (eskisini düşür). Bu kurala uyamayan bir sürüm bir kez
stop-first, kesinti duyurularak yayınlanır. sqlc sorgulardaki `*`'ı üretirken
sütun listesine açar, bu yüzden eski imaj yeni sütunları yok sayar.

### Teslim modu

`20261225110000` göçü [anlık bildirimlerin](push.md) `push_deliveries`
tablosuna varsayılanı olmayan `delivery_mode` sütununu ekler. Göçten önceki
satırlarda ve eski imaj çalışırken onun yazdıklarında bu alan `NULL` kalır.
Eski imaj denetim ve gerçek gönderim isteklerini aynı şekilde kaydettiği
için bu satırlara mod atanmaz. Süreleri dolunca süpürücü onları kapatır.
Yeni imaj `validate` veya `on` yazar. Veritabanı modun sonradan değişmesini
ve modla uyuşmayan `sent` veya `validated` sonucunu reddeder.

Önceki imaja dönerken şema yerinde kalır. Testte `down` sütunu, kısıtı ve
tetikleyiciyi kaldırır. Yine `up` çalıştırıldığında kuyruk korunur, tüm eski
satırların modu `NULL` olur ve hiçbiri gönderilmez.

## Mevcut sürümlendirilmemiş veritabanını devralma

Eski kurulumlarda tablolar bulunmasına rağmen `schema_migrations` kaydı yoktur.
İlk otomatik çalıştırmada doğrulanmış mevcut şema açıkça baseline edilmelidir:

```env
DATABASE_MIGRATIONS_MODE=apply
DATABASE_MIGRATIONS_BASELINE_VERSION=20260919180000
```

Uygulama baseline kaydını yazmadan önce beklenen tabloları, kritik kolonları,
indeksleri ve kaldırılmış eski nesneleri kontrol eder. Şema doğrulanamazsa hiçbir
eski migration yeniden oynatılmaz ve servis başlamaz.

İlk başarılı açılıştan ve `schema_migrations` sürümü doğrulandıktan sonra
`DATABASE_MIGRATIONS_BASELINE_VERSION` kaldırılabilir. Sonraki dağıtımlarda yalnız
`DATABASE_MIGRATIONS_MODE=apply` kalmalıdır.

`migrate-down` yalnızca kontrollü ve yedekli bakım işlemleri içindir; uygulama
başlangıcında otomatik downgrade yapılmaz.

## Eski imaja geri dönüş

Migration'lar expand-only yazılır: eski imaj yeni sütunları yok sayar, bu
yüzden geri dönüşte şemayı geri almak gerekmez. Tek istisna SkyNotify ad
taşımasıdır (yukarıda): onun geri dönüşü `db/tasima/` dosyalarıyladır.

1. **Eski imaj `DATABASE_MIGRATIONS_MODE=apply` ile açılır** (skykit-go
   `pgmigrate`'e geçmiş imajlarda; bu değişiklikten önceki bir imaja dönüşte
   önce `off` yazın). Veritabanı sürümü imajın gömülü en yeni migration'ından
   büyük ve kirli değilse imaj hiçbir migration uygulamadan, sürüme
   dokunmadan açılır ve bir uyarı satırı yazar: `"level":"warn"`,
   `"version"` (veritabanının sürümü), `"embedded_version"` (imajın en yeni
   migration'ı). Kirli sürüm ya da imajda olmayan daha küçük bir sürüm
   (`no migration found for version …`) eskisi gibi servisi durdurur. Eski
   davranış: imaj gömülü kaynakta sürümü bulamaz, `log.Fatal` ile durur;
   start-first'te çalışan eski görev ayakta kalır ama sonraki her deploy ve
   yeniden başlama (gece sır rotasyonu dahil) açılamazdı.
2. **Down migration'ı koşmayın.** Yeni imaj çalışırken sütunları düşürmek
   onun sorgularını `column does not exist` ile düşürür; eski imaja dönüldükten
   sonra da gerekmez, sütunlar yerinde kalabilir.
3. **Yeniden ileri yayından hemen önce** geri dönüşün bıraktığı bayat
   değerleri temizleyin, sonra `DATABASE_MIGRATIONS_MODE=apply`'a geri dönüp
   yeni imajı deploy edin. Mail kuyruğu kirası (`20261009120000`) için: eski
   imaj satırı geri alırken ya da yeniden denerken `claimed_at`/`claimed_by`'ı
   bırakır ve sonra o satırı eski bir `claimed_at` ile `processing` yapabilir.
   Yeni görev böyle bir satırı kirası dolmuş sayıp eski görev gönderirken
   `pending`'e geri alır (çift e-posta). Temizlik bu satırları damgalama yoluna
   sokar (kira ilk görüldükleri an başlar). **Bu `UPDATE`'i yalnız eski imaj
   çalışırken, yeni imajı deploy etmeden önce koşun.** Yeni imaj ayaktayken
   koşulursa onun canlı taleplerinin `claimed_at`'i silinir: sonuç yazımları 0
   satır döner, satırlar yeniden damgalanır ve bir kira sonra `pending`'e
   geri alınır (çift e-posta).

   ```sql
   UPDATE mail_queue SET claimed_at = NULL, claimed_by = NULL WHERE status IN ('pending', 'processing');
   ```

## SkyNotify ad taşıması ([ADR 0091](https://github.com/skylab-kulubu/e-skylab/blob/main/docs/adr/0091-skymail-is-renamed-skynotify-and-the-name-skymail-goes-to-the-club-mailbox.md))

Servis tek pencerede yeni adına taşınır; eski ad için istisna yok. Bu, yukarıdaki
expand/contract kuralına uyamayan tek sürümdür ve stop-first, kesinti duyurularak
yayınlanır: eski görev durmadan yeni görev başlamaz.

- **Şema:** `20261125090000_rename_to_skynotify` listelerin arama
  fonksiyonunu `skynotify_search_fold()` adıyla aynen yeniden kurar ve eski
  adı düşürür; servisin adını anan sütun ve tablo yorumları yeni adı anar.
  Eski imaj eski fonksiyonu çağırdığı için yeni şemada açılmaz.
- **Veri:** satırlarda saklı biçim kimlikleri (Visual belge türü, takipsiz
  bağlantı özniteliği, SkyNotify'ın kendi postalarının `sent_by` değeri)
  golang-migrate'e girmez. `db/tasima/` altındaki dosyalar pencerede, uygulama
  başlamadan önce, sunucuda konteynerin süper kullanıcısıyla tek işlemde
  (`psql -X -v ON_ERROR_STOP=1 -1 … -f`) koşar; her dosyanın başı ne yaptığını,
  denetimlerini ve çıktısını anlatır:
  - `veri-olcum.sql`: salt okur sayım (Ö8, karşılaştırma, doğrulama);
  - `veri-ileri.sql`: eski kimliklerden yenilere;
  - `veri-geri.sql`: tersi, gövdesi `veri-ileri.sql`'in aynısı;
  - `sema-geri.sql`: down migration'ın şeması ve `schema_migrations`'ın önceki
    sürüme (`20261124200000`, `dirty=false`) dönüşü.
- **Sıra:** ileri: eski görev durur → `veri-ileri.sql` → yeni imaj açılır (şema
  göçü açılışta). Geri: yeni görev durur → `veri-geri.sql` → `sema-geri.sql` →
  eski imaj açılır (göç bulmaz).
- Testpostgres'te ileri → geri → ileri, satırlar baytı baytına aynı ve eski
  imajın şeması: `internal/migrations/skynotify_tasima_test.go`.
- Pencere kapandı (26.11 yayını); sonraki göçler girdi. `sema-geri.sql`
  yalnız `20261125090000`'da çalışır: daha yeni bir sürümde hiçbir şey
  değiştirmeden reddeder (test bunu da dener). Bundan sonra geri dönüş
  sonraki göçlerin down'larıyla olur.

## lock_timeout

`20261203120000`'den sonraki her `.up.sql` ve `.down.sql` kilit almadan önce
`SET lock_timeout = '5s';` ile başlar, `RESET lock_timeout;` ile biter: uzun
bir işlemin arkasında sıraya giren `ALTER TABLE` tablonun bütün okuma ve
yazmalarını bekletmez, 5 saniyede düşer ve görev yeniden başlar. Bunu
taşımayan yeni bir dosya CI'da kırmızıdır
(`internal/migrations/lock_timeout_test.go`);
tek istisna, tek ifadesi `CREATE`/`DROP INDEX CONCURRENTLY` olan dosyadır:
`SET` eklenirse dosya işlemde koşar ve `CONCURRENTLY` çalışmaz.

## Doğrulama dosyası

Her yeni göçün yanında `<sürüm>.verify.sql` durur: tek deyim,
`SELECT CASE WHEN <koşul> THEN 1 ELSE 0 END;`. Göçten önce `0`, sonra
`1` döner ve aynı yayındaki sonraki göçlerden sonra da `1` kalır; yayın göçün
uygulandığını bununla anlar. Dosyanın varlığına ve biçimine Migrations iş akışı, verdiği
yanıta gerçek Postgres'te `internal/migrations/verify_files_test.go` bakar.
Eski göçlerden istenmez.

Yayın, getirdiği bütün göçlerin sorgularını ilk göç uygulanmadan önce koşar.
Bu yüzden sorgu, aynı yayındaki önceki göçler henüz yokken de hata vermeden
`0` dönmelidir. Örnek: bir göç `notes` tablosunu açıyor, sonraki ona sütun
ekliyor. Sütunun sorgusunda `'public.notes'::regclass` tablo yokken hata verir
ve yayın durur; `to_regclass('public.notes')` ise `NULL` döner, sorgu `0` der:

```sql
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_attribute
    WHERE attrelid = to_regclass('public.notes') AND attname = 'pinned' AND NOT attisdropped)
THEN 1 ELSE 0 END;
```

Test her dosyayı, dosyası olan en eski göçe kadar önceki her göçten önce de
sorar. Sorgu önceki bir göç olmadan `0` diyemiyorsa (ör. düşürülen sütunu
arıyorsa ya da bir tablonun satırlarını okuyorsa) o önceki göç production'a
ayrı bir yayında çıkar; sonra testteki `needsReleased` listesine dosyanın
sürümü, o göç ve nedeni yazılır.

Daha sonraki bir yayın dosyanın baktığı tabloyu ya da sütunu kaldırırsa dosya
`0`'a döner. Yayımlanmış dosya değişmez ve silinmez; kaldıran göçün PR'ı
testteki `removedLater` listesine eski sürümü, kaldıran göçü ve nedenini yazar.

Sorgu `information_schema` yerine `pg_catalog`'u okusun (sütun için
`pg_attribute`, `NOT attisdropped`): `information_schema` yalnız rolün yetkili
olduğu nesneleri gösterir, göç uygulanmışken `0` dönebilir.

## Kirli (dirty) sürüm

Bir migration yarıda kalırsa golang-migrate sürümü `dirty` bırakır ve servis
açılmaz (`database migration version … is dirty`). SkyNotify'ın migration
dosyaları tek örtük işlemde koşar: başarısız olan dosyanın değişiklikleri geri
alınmıştır. Nedeni giderdikten sonra (ör. `20261009120000`'in 5 saniyelik
`lock_timeout`'u: `mail_queue`'yu uzun tutan işlemi bitirin) sürümü bir
önceki migration'a çekip yeniden deploy edin:

```sql
UPDATE schema_migrations SET version = 20260925200000, dirty = false;
```

Değer, başarısız migration'dan bir önceki sürümdür; `db/migrations`'daki
sıraya bakın.

`CREATE INDEX CONCURRENTLY` taşıyan bir migration yarıda kalırsa geride
`INVALID` bir indeks kalabilir. Dosyada `IF NOT EXISTS` yoktur. **Yalnız yarıda
kalan migration'ın indeksine** bakın; öncekinin indeksi geçerli ve uygulanmıştır,
ona dokunmayın (düşerse sürüm geri çekildiği için bir daha kurulmaz).

| Kirli sürüm | İndeks | Sürümü şuna çekin |
|---|---|---|
| `20261012130100` | `idx_mail_queue_pending_system` | `20261012130000` |
| `20261012130200` | `idx_mail_queue_pending_bulk` | `20261012130100` |
| `20261012180100` | `idx_mail_tasks_content_kept` | `20261012180000` |
| `20261013140100` | `idx_mail_tasks_content_mask_due` | `20261013140000` |
| `20261013140200` | `idx_mail_tasks_template` | `20261013140100` |
| `20261015120100` | `idx_mail_queue_tracking_token` | `20261015120000` |
| `20261015120200` | `idx_mail_queue_tracking_subject` | `20261015120100` |
| `20261015120300` | `idx_mail_tasks_tracking_open` | `20261015120200` |
| `20261020130100` | `idx_mail_tasks_notification` | `20261020130000` |
| `20261025190100` | `idx_mail_queue_news_once` | `20261025190000` |
| `20261025190200` | `idx_mail_tasks_news_audience` | `20261025190100` |
| `20261031120100` | `idx_mail_tasks_news_audience_open` | `20261031120000` |
| `20261031120200` | `idx_mail_tasks_news_audience` | `20261031120100` |
| `20261202160100` | `idx_mail_queue_recipient_address` | `20261202160000` |
| `20261222220100` | `idx_mail_tasks_paused` | `20261222220000` |
| `20261223120100` | `idx_mail_tasks_schedule_due` | `20261223120000` |
| `20261223180200` | `idx_inbox_items_once_per_send` | `20261223180100` |
| `20261224110000` | `idx_mail_tasks_news_audience_live` | `20261224100100` |
| `20261224110100` | `idx_mail_tasks_news_audience_open` | `20261224110000` |
| `20261226020100` | `idx_mail_queue_task_person` | `20261226020000` |
| `20261231210000` | `idx_mail_queue_sent_at` | `20261226040000` |

`20261031120200` ve `20261224110100` indeksi kurmaz, düşürür: aşağıdaki sonuç
ne olursa olsun yalnız sürümü çekin, dosya yeniden koşunca düşürür.

Önce indeksin durumuna bakın (salt okunur):

```sql
SELECT indexrelid::regclass, indisvalid FROM pg_index WHERE indexrelid::regclass::text IN (
  'idx_inbox_items_once_per_send',
  'idx_mail_queue_news_once',
  'idx_mail_queue_pending_bulk',
  'idx_mail_queue_pending_system',
  'idx_mail_queue_recipient_address',
  'idx_mail_queue_sent_at',
  'idx_mail_queue_task_person',
  'idx_mail_queue_tracking_subject',
  'idx_mail_queue_tracking_token',
  'idx_mail_tasks_content_kept',
  'idx_mail_tasks_content_mask_due',
  'idx_mail_tasks_news_audience',
  'idx_mail_tasks_news_audience_live',
  'idx_mail_tasks_news_audience_open',
  'idx_mail_tasks_notification',
  'idx_mail_tasks_paused',
  'idx_mail_tasks_schedule_due',
  'idx_mail_tasks_template',
  'idx_mail_tasks_tracking_open'
);
```

- İndeks yoksa: yalnız sürümü yukarıdaki değere çekin.
- `indisvalid = false` ise: o indeksi düşürün (işlem dışında, tek başına),
  sonra sürümü yukarıdaki değere çekin. Örnek, `20261012130200` için:

  ```sql
  DROP INDEX CONCURRENTLY IF EXISTS idx_mail_queue_pending_bulk;
  ```

- `indisvalid = true` ise: süreç ölmüş olsa da Postgres indeksi bitirmiştir.
  Düşürmeyin; sürümü kirli migration'ın kendisine temiz olarak yazın:
  `UPDATE schema_migrations SET version = 20261012130200, dirty = false;`

Böyle bir migration kilit beklemez ama kendisinden önce başlamış işlemlerin bitmesini bekler; gece
yedeğinin `pg_dump`'ı sürerken deploy etmeyin.

Sürüm kirli kaldıkça **eski imaj da `apply` modunda açılmaz** (o da kirli
sürümü görüp durur); eski imaja dönmek tek başına kurtarmaz. Kurtarma bitene
kadar her deploy ve yeniden başlama, gece sır rotasyonunun yeniden deploy'ları
dahil, başarısız olur (start-first'te çalışan görev ayakta kalır).

## Hassas içerik kilidi (`template_key_content_locked()`)

Kilit listesine sözcük ya da önek ekleyen bir migration, o anahtarlara uyan
şablonların maskelenmemiş gönderimlerini yeniden sıraya koymalıdır
(`UPDATE mail_tasks SET content_mask_due = true WHERE template_id IN (…)
AND content_masked_at IS NULL AND content_cleared_at IS NULL`). Koymazsa daha
önce "hassas değil" diye bakılmış gönderimler maskelenmez: ham içerik kalır,
panel sonsuza dek `pending` der. Şablonun `content_sensitive` ya da `key`
değişikliği bunu `templates_mask_due` tetikleyicisiyle zaten yapar.

## Veritabanı bağlantıları (`DATABASE_URL`)

`DATABASE_URL` havuz sınırı taşıyabilir ve taşımalıdır:
`postgres://…/skynotify?sslmode=…&pool_max_conns=5`. Yoksa pgx'in varsayılanı
max(4, CPU) olur. Bir görev ana havuz + `/ready`'nin kendi 1 bağlantısını
tutar (migrate ederken geçici 1 + golang-migrate'in kendi bağlantısı);
start-first deploy'da iki görev birlikte. `pool_*` ayarları yalnız havuza
gider, migration bağlantıları onları atar.
