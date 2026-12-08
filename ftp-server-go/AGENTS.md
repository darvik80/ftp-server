# Правила подпроекта `ftp-server-go`

Роль агента и режим ответов задаёт корневой [AGENTS.md](../AGENTS.md). Здесь — только специфика Go.

## Стек и запуск

- Go 1.27 (`go.mod`). Зависимости: `spf13/viper` (конфиг), `gorm.io/gorm` + `glebarez/sqlite` (учётки), `golang.org/x/crypto/argon2` (хэш пароля), `golang.org/x/sync/errgroup`, `panjf2000/gnet/v2` (управляющий транспорт `gnet`).
- Запуск: `go run .` (из этой папки). Файл `config.json` необязателен: все ключи имеют дефолты, список — в [config.example.json](config.example.json). Переменные окружения перекрывают файл: `FTP_TRANSPORT`, `FTP_ADDRESS`, `FTP_PORT`, `FTP_PUBLIC_IP`, `FTP_MAX_SESSIONS`, `FTP_DB_URI`, `FTP_ROOT`, `FTP_LOG_LEVEL`, `FTP_LOG_FILE`, `FTP_LOG_CONSOLE_LEVEL` (см. `envOverrides` в `internal/config/config.go`). `server.transport` выбирает управляющее соединение: `std` (стандартная библиотека) и `gnet` (событийные циклы `panjf2000/gnet/v2`) — оба работают и отвечают одинаково, расходятся только в том, как читают команды и кто владеет сокетом.
- На этой машине `go test` упирается в дисковый I/O (25–50 с на полностью кэшированный прогон) — не молотить тесты на каждый чих.

## Текущее состояние

- Реализовано handshake-ядро и команды передачи данных: `USER`, `PASS`, `QUIT`, `NOOP`, `HELP`, `FEAT`, `SYST`, `OPTS`, `TYPE`, `MODE`, `STRU`, `PORT`, `PASV`, `ABOR`, `LIST`, `NLST`, `RETR`, `STOR`, `APPE`, `DELE`, `MKD`, `RMD`, `RNFR`, `RNTO`, `PWD`, `CWD`, `CDUP`. Канал данных поднимается на команде передачи, не на `PORT`/`PASV`, и живёт один перенос: после `226`/`426` нужна новая `PORT`/`PASV`.
- `TYPE A` переводит концы строк в обе стороны (`internal/service/engine/ascii.go`): сетевой `CRLF` ↔ конец строки локальной платформы. Правило, а не факт машины, — `localEOL` задаётся кодом, а не ОС, иначе пять реализаций разошлись бы по платформам. Копия байтов идёт в отдельной goroutine переноса, управляющее соединение читается параллельно — только поэтому `ABOR` доходит до движка посередине передачи; до `Transfer.End` следующая команда движком не исполняется (исключение — `ABOR`), иначе её ответ встал бы перед итоговыми `226`/`426`. На `REST`, `STAT`, `STOU`, `MLSD`/`MLST`, `SIZE`/`MDTM` отвечают `502`; `MODE Z` при этом — `504`, потому что режим стрима распознан, а величина нет. Колонки `home` и `can_write` в схеме учётной записи есть, `home` нормализуется при входе и не выпускает сессию за `filesystem.root`; права на запись проверяют `STOR`/`APPE`/`DELE`/`MKD`/`RMD`/`RNFR`/`RNTO` (отказ — `550`, не `532`). Граница chroot живёт в `internal/service/engine/filesystem` (`resolve`), а не в движке. Чек-лист расхождений — в [docs/architecture.md](docs/architecture.md), раздел «Чем текущий код отличается».
- Тесты: `go test ./internal/...` (белый ящик в пакетах `config`, `engine`, `engine/filesystem`, `protocol`, `server/std`). Сборка тестов требует, чтобы `internal/config` читал конфиг из явного каталога — файл с диска в юнит-тестах не используется. Цели `Makefile`: `make test`, `make vet`, `make fmt`, `make check` (fmt-check + vet + test), `make build`.

## Конвенции

- Реализация протокола живёт в `internal/`, точка входа `main.go` только собирает конфигурацию, выбирает транспорт по `server.transport` (`newTransport`) и запускает сервер. Команды движка раскладываются по объекту, над которым работают: каталоги (`CWD`/`CDUP`/`PWD`/`MKD`/`RMD`/`LIST`/`NLST`) в `cmd_dir.go`, файлы (`RETR`/`STOR`/`APPE`/`DELE`/`RNFR`/`RNTO`) в `cmd_file.go`, учётная запись (`USER`/`PASS`/`QUIT`/`NOOP`/`HELP`) в `cmd_user.go`, адреса канала и прерывание (`PORT`/`PASV`/`ABOR`) в `cmd_mode.go`, окружение (`SYST`/`FEAT`/`OPTS`/`TYPE`/`MODE`/`STRU`) в `cmd_env.go`. Признак — объект, а не наличие канала: `LIST`/`NLST` тоже отдают `Decision.Transfer`, но их объект — каталог. Коды и тексты ответов, `quotePath` и `modeName` — `cmd.go`, перевод пути (`resolve`/`realPath`) — `session.go`. Новая команда правит свой предметный файл, а не тот, где лежит похожий код. Внутрь транспорта протокол не проникает: обе реализации вызывают один и тот же `engine.Engine`, а рамки ответа и снятие IAC берут из `internal/service/protocol`. Новая команда или новый код ответа появляется в движке, а не в транспорте: разведение протокола по транспорту (как и по языку) запрещено.
- Тесты `internal/service/engine` называются по исходнику, который проверяют: `cmd_dir_test.go`, `cmd_file_test.go`, `cmd_env_test.go`, `cmd_user_test.go`, `mode_test.go`, `session_test.go`, `ascii_test.go`, `transfer_test.go` (механика канала и слот переноса), `engine_test.go` (контракт `Exec`: handshake, гейт авторизации, неизвестная и нереализованная команды, закрытие сессии). Общие фикстурные хелперы (`fakeFS`, `newTestEngine`, `wantCode`, `withActiveData`) — в `helpers_test.go`. Файл тестов не должен переживать исходник, из которого вырос: имя-призрак хуже, чем новый файл.
- Ошибки передавать через `fmt.Errorf("…: %w", err)`; коды ответов RFC 959 типизировать (первая цифра = класс ответа), а не держать строками в местах вызова.
- Конфигурация только из `internal/config` — значения порта, диапазона пассивных портов и корня каталога не захардкодить.

## Область реализации

Шаг 1 — [RFC 959](../docs/rfc-959.md), [RFC 1123](../docs/rfc-1123.md), [RFC 854](../docs/rfc-854.md); чек-лист брать из [../docs/kb/requirements.md](../docs/kb/requirements.md), не из памяти о протоколе.

## Справочные материалы

Целевая схема сервера — [architecture.md](docs/architecture.md): один движок, два транспорта управляющего соединения (stdlib и gnet), SQLite и общий канал данных. go-netty из плана исключён (см. начало `architecture.md`: нет адреса привязанного `Listener`, host отбрасывается при bind, нет half-close). Разбор [go-netty](docs/ref/go-netty.md) и [gnet](docs/ref/gnet.md) лежит рядом как справочный материал: в них описаны объекты и интерфейсы, методы, жизненный цикл, модель конкурентности и примеры HTTP/SOCKS5. Эти страницы помогают выбирать механизм реализации, но не заменяют общие требования из [docs/kb/requirements.md](../docs/kb/requirements.md) и не подменяют схему из `architecture.md`.

## На что смотреть в Go именно

- Два соединения (управляющее + данных) — это две разные TCP-сессии на один сокет-Listener нельзя «подменить» одним goroutine-циклом без явной модели состояния сессии.
- Управляющий поток читается как NVT ASCII поверх TCP ([RFC 854](../docs/rfc-854.md)): разделитель CRLF, возможны Telnet IAC-байты — их снимает `StripTelnetIAC` (`internal/service/protocol/telnet.go`) до разбора команды; `IAC IAC` даёт литеральный `0xFF`, `IAC SB … IAC SE` выбрасывается целиком.
- Активный режим (`PORT`) требует исходящего подключения сервера к клиенту — на Windows/с firewall это отдельная история с правами и диапазонами.
