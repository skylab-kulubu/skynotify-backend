# Zamanlanmış gönderim

Bir liste, bir Keycloak grubu ya da tek kişi için şimdi yazılan, sonra giden
gönderim. Gönderim hemen açılır (kimliği, şablon sürümü, değişkenleri ve
beyanları bellidir) ama kuyruğa satır yazmaz. Zamanı gelince alıcıları **o an**
okunur ve sıradan bir gönderim gibi kuyruğa girer.

Durumu `mail_tasks.schedule_state`'tedir: `scheduled` (zamanını ya da yeniden
denemeyi bekliyor), `firing` (bir süreç alıcılarını yazıyor), `fired` (gitti),
`fire_failed` (gidemedi, artık gitmez; neden `fire_error`'dadır), `cancelled`.
Hemen giden gönderimde boştur. `mail_task_status()` ilk ikisinde `scheduled`,
gidemeyende `fire_failed` döner.

## Saklama, hesap silme, geri yükleme

- Bekleyen gönderimin içeriğine, değişkenlerine ve takibine süre dolumu
  dokunmaz. Süreler gittiği, gidemediği ya da iptal edildiği andan sayılır.
- Tek postanın alıcısı gidene kadar gönderimin kendisinde durur
  (`schedule_recipient_name`, `schedule_recipient_email`), gidince kuyruk
  satırındadır; gidemeyen ya da iptal edileninki içeriğiyle birlikte silinir.
- Hesap silme, silinen kişiye gidecek ya da onu anan bekleyen gönderimi
  durdurur (`account_erased`). Alıcıları o sırada yazılıyorsa bekler, sonra
  kişiye yazılan satırı siler. Silinen kişinin başkaları için zamanladığı
  gönderim zamanı gelince `sender_not_allowed` olur.
- Yedekten geri yüklemede `queue-close-restored` yedeğin getirdiği zamanlanmış
  gönderimlerden vazgeçer (`restored`):
  [data-lifecycle.md](data-lifecycle.md#backup-and-restore).
- İkisinde de gönderimin olaylarına `schedule_failed` yazılır ve gönderene posta
  gitmez; nedeni gönderimin sayfasında okunur. Motorun olaylarına
  (`mail_engine_events`) yalnız `account_erased` yazılır.

## Göç ve geri dönüş

`20261223120000` (sütunlar, yalnız ekleme) ve `20261223120100` (zamanı gelenleri
bulan kısmi indeks, `CONCURRENTLY`). Eski imaj zamanlanmış gönderimi tetiklemez:
imaj geri alınırsa gönderimler yeni imajı bekler; 2 saatten çok beklerse
`too_late` olur. Eski imaj bekleyen gönderimi iptal de edemez
(`409 mail_task.not_bulk`): gerekiyorsa imajı geri almadan iptal edin. Göçün
geri alınması bekleyen gönderimleri iptal eder.
