# testpostgres

Veritabanı testleri için PostgreSQL. Bir paketin testleri tek sunucuyu paylaşır; her test kendi
veritabanında koşar ve veritabanı testten sonra silinir. Göçler paket başına bir kez uygulanır.

| İşlev | Ne verir | Ne zaman |
|---|---|---|
| `StartMigrated(t)` | Bütün göçleri uygulanmış veritabanı (şablonun kopyası) | Varsayılan |
| `StartDatabase(t)` | Boş veritabanı | Göçlerin kendisini sınayan testler; göçleri baştan uygularlar |
| `StartServer(t)` | Teste özel sunucu, içinde `skynotifytest` | Sunucuyu değiştiren ya da konteynerindeki `pg_dump` gibi araçları kullanan testler |

## Nasıl çalışır

1. `go test` her paketi ayrı süreçte koşar. Süreçte ilk isteyen test sunucuyu açar (`sync.OnceValues`).
2. İlk `StartMigrated` çağrısı `migrated` adlı veritabanını açar, göçleri ona uygular ve bağlantıya kapatır:
   hiçbir test şablonu değiştiremez, `CREATE DATABASE … TEMPLATE` de bağlantısı olmayan bir şablon ister.
3. Her test `CREATE DATABASE test_N TEMPLATE …` ile kopyasını alır, bitince `DROP DATABASE … WITH (FORCE)` siler.
4. Sunucu hiçbir testin olmadığı için `t.Cleanup` ile kapatılamaz. Konteynerin ana süreci, test sürecinin
   borusunu okuyan bir `cat`'tir: test süreci bitince boru kapanır, konteyner durur, `--rm` onu siler.
5. Docker yoksa ya da çalışmıyorsa testler atlanır. Docker varken açılamayan sunucu testleri düşürür; iletide
   sunucunun son çıktısı yazar. Port beklemesi (3 dakika) imajın indirilmesini de kapsar.

## Başka bir depoya taşırken

- `postgres.go` ve `shared.go` dosyalarını al; `migrations.Run` çağrısını o deponun göç işleviyle değiştir.
  Göç paketinin testleri bu paketi kullanıyorsa dış test paketinde (`package migrations_test`) olmalıdır, yoksa
  içe aktarma döngüsü oluşur.
- Testlerde "sunucu aç + göçleri uygula" ikilisini `StartMigrated` ile değiştir. Göç testlerine dokunma.
- Sunucu düzeyinde iş yapan testleri ara: `CREATE ROLE`, `ALTER SYSTEM`, sabit veritabanı adı, `docker exec`.
  Bunlar `StartServer` kullanır. `pg_stat_activity` sorguları `datname = current_database()` ile süzülmelidir.
  Oturum düzeyi danışma kilitleri (`pg_advisory_lock`) veritabanına özeldir, sorun çıkarmaz.
- Kopyalar WAL yazar: veri `tmpfs` üzerindeyse `max_wal_size` küçük olmalıdır.
- Değişiklikten önce ve sonra koşan test adlarını karşılaştır; atlanan test olmamalı.
