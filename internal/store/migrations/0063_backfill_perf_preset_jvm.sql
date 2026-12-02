-- +goose Up
-- Бэкфилл: JVM-серверы, созданные до пресета v2, не несут стампа вовсе и потому
-- идут без всякого GC-тюнинга. Ставим им v2-jvm — половину пресета, которая
-- применима задним числом. Дефолты server.properties и посеянные конфиги им НЕ
-- достаются: сервер уже существует, его настройки и файлы принадлежат админу.
--
-- Флаги подхватятся на следующем старте: EnsureCurrent — PreStart-хук, он видит
-- env-дрейф и пересоздаёт контейнер (комментарий рядом с UpdateServerVersion в
-- internal/api/service.go; ссылаемся на имя функции, не на номер строки — тот
-- протухает быстрее, чем живёт эта миграция). Работающие серверы не рестартуют.
--
-- PUMPKIN — ядро на Rust, VELOCITY — прокси: JVM-флаги там не значат ничего.
-- Строки, уже несущие стамп (v1), не трогаются. Список типов обязан совпадать с
-- provision.jvmCore — это проверяет TestBackfillMigrationMatchesJVMCore.
UPDATE servers
   SET perf_preset = 'v2-jvm'
 WHERE perf_preset = ''
   AND upper(type) IN ('PAPER', 'PURPUR', 'VANILLA', 'FORGE', 'NEOFORGE', 'FABRIC', '');

-- +goose Down
UPDATE servers SET perf_preset = '' WHERE perf_preset = 'v2-jvm';
