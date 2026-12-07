# Архитектура Go-сервера

Эта страница описывает, как в `ftp-server-go` раскладываются движок, транспорты и база и какими объектами они обмениваются. Один протоколный движок обслуживает три варианта управляющего соединения — стандартную библиотеку, go-netty и gnet, — а SQLite и канал данных у них общие. Обязательный набор команд и коды ответов здесь не вводятся: они остаются в [requirements.md](../../docs/kb/requirements.md).

Рядом лежат разборы самих библиотек, [go-netty](ref/go-netty.md) и [gnet](ref/gnet.md). Там разобрано, как устроены чужие циклы и каналы. Здесь — какие собственные объекты стоят между этими циклами и FTP. Рисунок ниже — карта владения, а не текст объяснения: в рамках только подписи, связный разбор идёт следом.

Текущий код к этой схеме ещё не приведён. В конце страницы показано, в каких местах он с ней расходится.

![Один движок, три транспорта, база и канал данных](architecture.png)

## Как устроено владение

Сборка начинается в `main`. Он читает конфигурацию, открывает SQLite, создаёт один экземпляр `Engine` и поднимает ровно один транспорт. Какой именно, задаёт конфиг: `std`, `gonetty` или `gnet`.

Дальше каждый слой держит своё состояние. Движок ведёт FTP-сессию: помнит, вошёл ли пользователь, в каком каталоге тот находится и какое представление выбрано, и решает, какой ответ вернуть на команду. Транспорт в смысл команды не вникает. Он принимает управляющее соединение, снимает с потока готовую строку и записывает обратно уже собранный текст, а по простою закрывает сокет. Пока идёт передача файла, канал данных открывает второе соединение и копирует по нему байты. Учётки лежат в SQLite, сами файлы — в каталоге `server.root`.

| Объект | Владелец | Что у него есть | Чего у него нет |
|---|---|---|---|
| `Session` | один владелец на соединение | вход, каталог, `TYPE`/`MODE`/`STRU`, адрес данных, сокет `PASV` | `net.Conn` управляющего соединения, канал go-netty, `gnet.Conn`, `*sql.DB` |
| `Engine` | процесс, один экземпляр | команды, политика путей, снимки учёток, таймауты канала | карта сокетов |
| Транспорт | принятое управляющее соединение | сокет, разбор кадра, запись ответа | разбор смысла команды, открытие канала данных |
| Канал данных | одна передача | `Dial`/`Accept`, копирование байтов, свой дедлайн | поля сессии после закрытия |
| SQLite | процесс | учётки | сессии, текущий каталог, байты файлов |

Управляющее соединение продолжает читаться и во время передачи. Сейчас копирование идёт в той же goroutine, что читает команды: `LIST` короток и блокирует разговор ненадолго. К этому возвращаются, когда появятся `RETR`/`STOR` больших файлов и `ABOR` — тогда передачу выносят в свою goroutine, а сессия хранит её состояние, чтобы прерывание было куда доставить.

Из этого же следует, где вызывать методы движка. gnet ходит в базу и в файлы из worker-а: `Exec`, `RunTransfer` и `CompleteTransfer` внутри `OnTraffic` задержали бы остальные сокеты этого цикла. Сам цикл только отделяет строку и, когда worker закончил, пишет ответ через `Wake`. У std и go-netty на соединение и так приходится своя goroutine с блокирующим чтением, поэтому те же методы вызываются прямо в ней и чужих клиентов не задерживают.

На Windows к этому добавляется оговорка про сам gnet. Модель, разобранная в [справочнике](ref/gnet.md), построена на epoll и kqueue. Методы адаптера те же — `OnTraffic`, `Conn.Context`, `Wake`, — но здешний процесс ту unix-схему не исполняет, и сравнение скорости на этой машине её не покажет.

## Интерфейс Engine

Транспорты зависят от интерфейса `Engine`, а не от конкретной структуры. `New` возвращает этот интерфейс и сразу регистрирует команды внутри реализации. Снаружи карту пополнить нельзя, так что у трёх транспортов оказывается один и тот же набор.

```go
type Engine interface {
	RegisterCommands()
	OpenSession(local, remote string) *Session
	Greet(s *Session) Reply
	Exec(ctx context.Context, s *Session, line string) Decision
	RunTransfer(ctx context.Context, s *Session, t *Transfer) TransferResult
	CompleteTransfer(ctx context.Context, s *Session, result TransferResult) Reply
	CloseSession(s *Session, reason CloseReason) Reply
}

func NewDefaultEngine(cfg *config.Config, accounts account.Accounts, files filesystem.Filesystem) Engine
```

Методы идут по жизни соединения. `OpenSession` создаёт сессию в момент `accept` и сразу выставляет `AuthNone`, `TYPE A`, `MODE S` и `STRU F`, чтобы транспорт не собирал структуру сам и не забывал стартовые значения; `local` — адрес, на который пришёл коннект, он нужен `PASV`, когда в конфиге не задан публичный. `Greet` следом возвращает `220`: текст приветствия тогда один на все три транспорта. `Exec` вызывается на каждую готовую строку и возвращает `Decision`. `RunTransfer` открывает канал по `Session.Data`, копирует байты и возвращает итог. `CompleteTransfer` ставит передаче финальный код. `CloseSession` закрывает данные и при необходимости возвращает прощальный ответ.

| Метод | Когда вызывается | Что возвращает |
|---|---|---|
| `OpenSession` | принят клиент | сессия с `AuthNone`, `TYPE A`, `MODE S`, `STRU F` |
| `Greet` | сразу после `OpenSession` | ответ `220` |
| `Exec` | готова строка команды | `Decision` |
| `RunTransfer` | в `Decision` есть `Transfer` | `TransferResult` |
| `CompleteTransfer` | передача закончилась или канал не открылся | `226`, `425`, `426` или `451` |
| `CloseSession` | управляющее соединение закрывается | прощальный ответ либо пустой `Reply` |

Отдельного `error` у `Exec` нет. Отказ протокола — синтаксис, неизвестная команда, неверный вход, недоступный путь — приходит внутри `Decision` кодами `501`, `502`, `530` или `550`. Если процесс останавливают и контекст отменён, движок отвечает `421` и ставит `Decision.Close`.

Строка к этому моменту уже очищена транспортом: с неё сняты CRLF и байты Telnet IAC. Движок считает командой первое слово и сравнивает его без учёта регистра. Всё, что стоит после первого пробела, остаётся одним аргументом, поэтому пробел в пароле или в пути не разрезает команду на части.

Нулевой код у `Reply` означает, что в сокет писать нечего. `CloseSession` пользуется этим дважды: когда клиент просто закрыл соединение и когда `QUIT` уже отправил `221` из `Exec`.

```go
type CloseReason int

const (
	CloseClient CloseReason = iota // EOF, ответ не слать
	CloseQuit                      // 221 уже отправлен
	CloseIdle                      // 421
	CloseShutdown                  // 421
)
```

На одну сессию методы вызываются по очереди и всегда с одного владельца. Канал данных — `DataChannel`, то есть `io.ReadWriteCloser` поверх сокета: движок читает из `Transfer.Source` и пишет в него, а закрытие сокета входит в обязанности передачи, а не клиента.

## Session

Сессия описывает одно управляющее соединение. Создаёт её только `OpenSession`, и в ней нет ни сокета, ни соединения с базой: первое принадлежит транспорту, второе остаётся за `Accounts`.

```go
type AuthState int

const (
	AuthNone AuthState = iota
	AuthNeedPass
	AuthOK
)

type DataMode int

const (
	DataNone DataMode = iota
	DataActive  // PORT
	DataPassive // PASV
)

type Representation struct {
	Type byte // 'A' или 'I'; старт — 'A'
	Mode byte // 'S'
	Stru byte // 'F'
}

type DataEndpoint struct {
	Mode DataMode
	Ip   net.IP
	Port int
}

type Session struct {
	ID     string
	Local  net.IP // адрес, на котором принято управляющее соединение
	Remote string

	Auth     AuthState
	User     string
	Home     string // абсолютный корень учётки, уже проверенный
	CanWrite bool

	Dir  string // каталог внутри Home
	Repr Representation

	Data       *DataEndpoint // последний PORT или PASV
	listener   *net.TCPListener // сокет PASV: выделен на команде, израсходован на передаче
	RenameFrom string        // путь после RNFR, пока не пришёл RNTO

	LastCommand string
}
```

`Home` и `CanWrite` заполняются в момент успешного `PASS` и дальше живут как снимок учётки. Пока сессия открыта, движок не перечитывает строку пользователя из базы. Смена каталога и `TYPE` в SQLite не попадают: это состояние разговора, а не учётной записи.

Повторный `USER` на уже открытой сессии снова требует пароль и переводит её в `AuthNeedPass`. `RenameFrom` живёт только между `RNFR` и `RNTO`: любая другая команда его сбрасывает.

```mermaid
stateDiagram-v2
  [*] --> AuthNone
  AuthNone --> AuthNeedPass: USER
  AuthNeedPass --> AuthOK: PASS принят
  AuthNeedPass --> AuthNone: PASS отклонён
  AuthOK --> AuthNeedPass: USER
  AuthOK --> [*]: QUIT
```

Жизнь сокета — принят, закрыт, оборван — в этих полях не хранится. У трёх транспортов она устроена по-разному, и видит её транспорт.

## Decision и объекты передачи

`Decision` — это всё, что движок сообщает транспорту после одной команды: какой текст записать, нужно ли закрыть управляющее соединение и предстоит ли передача байтов.

```go
type Reply struct {
	Code  FtpCode
	Lines []string
}

type Decision struct {
	Reply    Reply
	Close    bool
	Transfer *Transfer
}

type TransferKind int

const (
	TransferRetr TransferKind = iota
	TransferStor
	TransferAppe
	TransferList
	TransferNlst
)

type Transfer struct {
	Kind TransferKind
	Path string // абсолютный путь внутри Home

	Source      io.ReadCloser  // RETR, LIST, NLST
	Destination io.WriteCloser // STOR, APPE
}

func (t *Transfer) closeFiles()

type DataChannel interface {
	io.ReadWriteCloser
}

type TransferStatus int

const (
	TransferDone TransferStatus = iota
	TransferConnFailed // 425, канал данных не открылся
	TransferAborted    // 426, обрыв посередине
	TransferLocalError // 451, файл или каталог
)

type TransferResult struct {
	Kind   TransferKind
	Status TransferStatus
	Err    error // в журнал; клиенту уходит код из Reply
}
```

У `Transfer` заполнена одна сторона: сервер отдаёт — `Source`, принимает — `Destination`. `DataChannel` — это обёрнутый сокет, и дедлайн у него свой (`server.data_io_timeout`), продлеваемый на каждый чанк: ограничение считает паузу в передаче, а не её общую длительность. `RunTransfer` закрывает сокет и файлы отложенно, до возврата результата: финальный ответ по RFC 959 уходит, когда канал уже закрыт, иначе клиент прочитает `226` раньше последних байт. Поле `Err` нужно журналу — клиенту сообщается только код.

Команды, которым канал не нужен, заполняют только `Reply`. `PORT` запоминает адрес в `Session.Data` и отвечает `200`: подключаться к клиенту на `PORT` рано, он ещё не готов принять. `PASV` сразу выделяет сокет — из диапазона `server.passive_from`/`server.passive_to`, а без диапазона ephemeral, — кладёт в `Session.Data` адрес, который уйдёт в `227`, и сам слушатель в сессию. Тип поля — `*net.TCPListener`, а не `net.Listener`: интерфейс про `SetDeadline` не знает, а окно приёма (`server.data_accept_timeout`) надо ставить именно на `Accept` в момент передачи — между `227` и командой может пройти сколько угодно времени, поэтому дедлайн на команду не переносят. Слушать приходится на всех интерфейсах: публичный адрес за NAT на машине отсутствует, и `bind` на него даёт `EADDRNOTAVAIL`.

Порядок держится один. `Exec` смотрит, выбран ли канал: команда передачи без `PORT`/`PASV` получает `503` вместо `150`, потому что повторять её без открытия канала бессмысленно. Дальше `RunTransfer` поднимает канал: сбой `Dial`/`Accept` — `425`, обрыв при копировании или отменённый контекст — `426`, ошибка чтения файла — `451`, успех — `226`. Транспорт пишет `Decision.Reply`, вызывает `RunTransfer`, по `TransferResult` вызывает `CompleteTransfer` и пишет вторую строку. Сокет слушания расходуется на одну передачу: `Session.CloseData` обнуляет и адрес, и listener, поэтому второй `LIST` без новой команды режима упирается в `503`, а не в чужой сокет.

```mermaid
sequenceDiagram
  participant T as Транспорт
  participant E as Engine
  participant P as Канал
  T->>E: OpenSession(local, remote)
  T->>E: Greet
  E-->>T: 220
  T->>E: Exec (LIST)
  alt без передачи
    E-->>T: Decision.Reply
  else канал не выбран
    E-->>T: Decision: 503
  else PORT или PASV был
    E-->>T: Decision: 150 + Transfer
    T->>T: записать 150
    T->>E: RunTransfer
    E->>P: Dial или Accept
    alt канал не открылся
      E-->>T: ConnFailed
      T->>E: CompleteTransfer
      E-->>T: 425
    else канал открыт
      E->>P: копировать Source
      E->>P: Close, closeFiles, CloseData
      E-->>T: Done, Aborted или LocalError
      T->>E: CompleteTransfer
      E-->>T: 226, 426 или 451
    end
  end
  T->>E: CloseSession
```

`QUIT` проходит через тот же `Exec` и возвращает `221` вместе с `Decision.Close`. Следующий `CloseSession` с причиной `CloseQuit` в сокет больше ничего не пишет. Пассивный слушатель и адрес данных снимает `Session.CloseData`: транспорт вызывает его по окончании каждой передачи и при разрыве управляющего соединения, чтобы ушедший между `PASV` и `LIST` клиент не оставил сокет слушать.

## Зависимости конструктора

`Accounts` и `filesystem.Filesystem` в интерфейс `Engine` не входят. Их реализуют соседние пакеты и передают в конструктор, а движок вызывает их сам, пока исполняет команду.

```go
type Account struct {
	Name     string
	Home     string // относительно server.root
	CanWrite bool
}

type Accounts interface {
	Authenticate(ctx context.Context, user, password string) (Account, error)
}

type FileInfo struct {
	Name  string
	Size  int64
	IsDir bool
	MTime time.Time
}

type DirEntry struct {
	Name    string
	IsDir   bool
	IsLink  bool
	Target  string // только для IsLink
	Size    int64
	ModTime time.Time
	Mode    os.FileMode
}

type Files interface {
	OpenRead(ctx context.Context, path string) (io.ReadCloser, error)
	OpenWrite(ctx context.Context, path string, append bool) (io.WriteCloser, error)
	ReadDir(ctx context.Context, path string) ([]DirEntry, error)
	Stat(ctx context.Context, path string) (FileInfo, error)
	Remove(ctx context.Context, path string) error
	Rename(ctx context.Context, from, to string) error
	Mkdir(ctx context.Context, path string) error
	Rmdir(ctx context.Context, path string) error
}
```

Корень файлов у процесса один: это `server.root` из конфига. `Account.Home` хранится относительно него. На `PASS` движок склеивает оба пути, чистит результат и проверяет, что тот остаётся внутри `server.root`. Абсолютный путь, записанный в базе, сам по себе клиенту каталог не открывает.

Слушатель пассивного режима появляется внутри `Exec` команды `PASV` и хранится в сессии: `227` отдаётся только после удачного `net.Listen`, а `Accept` делает ближайшая передача. Сокет принадлежит сессии, а не процессу — так не нужны карта слушателей по идентификатору сессии и гонка между двумя `PASV` подряд, а ушедший клиент освобождает порт вместе с сессией. Ценой простоты сокет занимает порт между передачами; при сотнях одновременных соединений слушатель выносят в общий пул и освобождают по таймауту. Исходящее подключение по `PORT` откладывается до канала данных: сокет нужен только когда передача уже началась.

Набор команд остаётся неэкспортируемой картой внутри реализации. Обработчик получает сессию и один аргумент и возвращает `Decision`. Транспорт до этой карты не добирается.

## SQLite

Базу открывает и закрывает `main`. К моменту `accept` она уже отвечает на `Ping`, а при остановке процесса закрывается там же. Движок получает интерфейс `Accounts` и `*sql.DB` не видит.

Драйвер — `modernc.org/sqlite`. Он собирается без cgo, так что на Windows не нужен отдельный набор инструментов для C. DSN в конфиг не кладётся: `store.Open` собирает его из пути и таймаута и сразу включает WAL, внешние ключи и `busy_timeout`.

`file:<path>?mode=rwc&_pragma=busy_timeout(<мс>)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)`

Относительный путь считается от рабочего каталога процесса, каталог файла создаётся до открытия. Размер пула берётся из конфига, запрос идёт с контекстом, чтобы остановка процесса прерывала ожидание блокировки.

Транзакция не длиннее одного вызова `Authenticate`. Держать её открытой на время `RETR` нельзя: писатель у SQLite один, а передача файла длится столько, сколько качается тело.

```json
"database": {
  "driver": "sqlite",
  "path": "data/ftp.db",
  "maxOpenConns": 4,
  "busyTimeoutMs": 5000
}
```

```go
type DatabaseConfig struct {
	Driver        string `mapstructure:"driver"`
	Path          string `mapstructure:"path"`
	MaxOpenConns  int    `mapstructure:"max_open_conns"`
	BusyTimeoutMs int    `mapstructure:"busy_timeout_ms"`
}
```

Ключи подписаны тегом `mapstructure`, потому что viper читает именно его. Дефолты и файл используют одни и те же имена, без смеси `snake_case` и `camelCase`, из-за которой сейчас часть дефолтов не попадает в поля.

На этом шаге хватает одной таблицы `users`.

| Колонка | Смысл |
|---|---|
| `id` | целый ключ |
| `name` | имя входа, уникальное без учёта регистра |
| `password_hash` | bcrypt или argon2id |
| `home` | каталог относительно `server.root` |
| `writable` | разрешены ли запись, удаление и переименование |
| `enabled` | выключенная учётка получает `530` |

Анонимный вход в коде не выделяется. Это обычная строка `anonymous` с пустым паролем и запретом записи.

Пароль в открытом виде, сессии, текущий каталог, адреса `PORT` и `PASV` и содержимое файлов в эту базу не пишутся. Сессия живёт в памяти, пока открыт сокет, а байты файла остаются на диске.

## Пакеты

```
internal/service/engine          интерфейс Engine, Session, Decision, команды
internal/service/engine          канал данных и слушатель PASV на net (default_data.go)
internal/service/engine/filesystem  Files поверх filesystem.root
internal/store                   SQLite и Accounts
internal/service/server          транспорт стандартной библиотеки
```

Пакетов под транспорты go-netty и gnet и отдельного пакета канала данных в дереве ещё нет: `default_data.go` лежит внутри `engine`, а `server` исполняет только `net` из стандартной библиотеки — имени транспорта в конфиге соответствует одна реализация.

Фабрика смотрит имя транспорта в конфиге и возвращает `service.Service`. У реализаций разные `Name` и `Run`, но движок, база и каталог передаются им одни и те же.

Канал данных при любом выборе остаётся на `net` из стандартной библиотеки. У go-netty публичный `Listener` не отдаёт адрес, к которому реально привязался сокет, а gnet не умеет добавить `PASV`-порт уже после старта. Оба ограничения разобраны в справочниках `ref/`. Сравнение трёх транспортов остаётся на том, чем они действительно различаются: как читается команда и кто владеет сессией.

## Чем текущий код отличается

Контракт `Engine` исполнен: `defEngine` держит карту обработчиков, `RegisterCommands` вызывается из `main`, `Exec` принимает сессию и возвращает `Decision`, а транспорт пишет и `Decision.Reply`, и итог передачи после `RunTransfer`/`CompleteTransfer`. `Session` создаётся на `accept` с `AuthNone` и `TYPE A / MODE S / STRU F`, `ID` берётся из счётчика процесса. Реализованы `USER`, `PASS`, `HELP`, `PORT`, `PASV`, `LIST`. `QUIT` среди них нет, поэтому `Decision.Close` транспорт пока читает только теоретически.

Чего нет:

- разбора команды как «первое слово + остаток». `parseCommand` режет строку по каждому пробелу, так что путь или пароль с пробелом доходит до обработчика кусками;
- проверки пути на выход за `Home`: `filesystem` склеивает корень процесса с тем, что прислал клиент, и `..` не отвергает. `Session.Home` и `Session.Dir` в `LIST` не участвуют — листинг идёт от общего корня, а не от каталога пользователя;
- `TYPE`, `RETR`, `STOR`, `NLST`, `MLSD`, `CWD`, `PWD`, `ABOR`. `Repr` поэтому константа до появления `TYPE`, а `MODE B` и `COMP`/`NONFILE` никто не меняет;
- `PassivePorts`: слушатель живёт в сессии, а порт берётся из `server.passive_from`/`server.passive_to` либо назначается ядром.
- `LIST` копируется в той же goroutine, что читает команды, — во время передачи `ABOR` не примется.

`227` собирается из `server.public_ip`, а сокет слушает все интерфейсы. Без заполненного `public_ip` в ответ уходит адрес управляющего соединения, то есть за NAT клиент получит внутренний адрес и в пассивном режиме не подключится.
