package engine

import (
	"ftp-server-go/internal/service/engine/filesystem"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// withActiveData делает вид, что PORT отправлен: сокет подключается только на
// передаче, поэтому для проверки кодов достаточно адреса.
func withActiveData(s *Session) {
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}
}

func TestExecRETR(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	fsys.mkFile("/a.txt", "one\ntwo\n")
	withActiveData(s)

	// TYPE A по умолчанию (§5.1): локальные переводы уходят в сеть как CRLF.
	d := e.Exec(ctx, s, "RETR /a.txt")
	wantCode(t, "RETR /a.txt", d, FTPCodeFileStatusOk)
	if got := d.Reply.Messages[0]; got != "Opening ASCII mode data connection for /a.txt" {
		t.Errorf("150 = %q", got)
	}
	if d.Transfer == nil || d.Transfer.Kind != TransferRetr {
		t.Fatalf("Transfer = %+v, want RETR", d.Transfer)
	}
	if got := readTransfer(t, d.Transfer); got != "one\r\ntwo\r\n" {
		t.Errorf("RETR в ASCII = %q, want CRLF", got)
	}
	if fsys.lastOpenRead != "/a.txt" {
		t.Errorf("открыт путь %q, want /a.txt", fsys.lastOpenRead)
	}
	if !fsys.lastReader.closed {
		t.Error("источник передачи не закрыт: дескриптор утечёт")
	}

	// TYPE I: байты не трогаются, иначе бинарная передача будет испорчена.
	wantCode(t, "TYPE I", e.Exec(ctx, s, "TYPE I"), FTPCodeCommandCompleted)
	withActiveData(s)
	if got := readTransfer(t, e.Exec(ctx, s, "RETR /a.txt").Transfer); got != "one\ntwo\n" {
		t.Errorf("RETR в IMAGE = %q, want исходные байты", got)
	}
}

func TestExecRETRFailures(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	fsys.mkFile("/a.txt", "x")
	fsys.mkDir("/dir")
	withActiveData(s)

	wantCode(t, "RETR", e.Exec(ctx, s, "RETR"), FTPCodeSyntaxErrorInParameters)
	wantCode(t, "RETR /missing", e.Exec(ctx, s, "RETR /missing"), FTPCodeFileUnavailable)
	wantCode(t, "RETR /dir", e.Exec(ctx, s, "RETR /dir"), FTPCodeFileUnavailable)

	// Открытие может отказать уже после успешного Stat (гонка, права): это 550,
	// канал тут ни при чём.
	fsys.openReadErr = errNoSuchFile
	wantCode(t, "RETR с ошибкой открытия", e.Exec(ctx, s, "RETR /a.txt"), FTPCodeFileUnavailable)
	fsys.openReadErr = nil
}

// TestExecRETRHome: путь отсчитывается от дома учётки, а побег наружу гасится до
// обращения к файловой системе.
func TestExecRETRHome(t *testing.T) {
	e, fsys, acc := newTestEngine(t)
	acc.home = "sub"
	ctx := t.Context()

	s := newSession(t, e)
	fsys.mkFile("/sub/in.txt", "inside")
	mustLogin(t, e, s, "ivan", "se cret")
	withActiveData(s)
	if s.Home != "sub" {
		t.Fatalf("Home = %q, want sub", s.Home)
	}

	wantCode(t, "RETR ../etc/passwd", e.Exec(ctx, s, "RETR ../etc/passwd"), FTPCodeFileUnavailable)
	// Путь уходит в filesystem внутри Home: «..» не поднимается над домом.
	if fsys.lastStat != "sub/etc/passwd" {
		t.Errorf("Stat пошёл на %q: побег из дома не погашен", fsys.lastStat)
	}

	// Внутри дома файл находится и по абсолютному, и по относительному пути.
	d := e.Exec(ctx, s, "RETR in.txt")
	wantCode(t, "RETR in.txt", d, FTPCodeFileStatusOk)
	if fsys.lastOpenRead != "sub/in.txt" {
		t.Errorf("открыт %q, want sub/in.txt", fsys.lastOpenRead)
	}
	// Копия не запускается: слот освобождается здесь, иначе следующая команда
	// ждала бы передачу, которой не будет.
	d.Transfer.Discard()
	withActiveData(s)
	d = e.Exec(ctx, s, "RETR /in.txt")
	wantCode(t, "RETR /in.txt", d, FTPCodeFileStatusOk)
	if got := readTransfer(t, d.Transfer); got != "inside" {
		t.Errorf("содержимое по каналу = %q", got)
	}
}

func TestExecSTOR(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	withActiveData(s)

	// IMAGE: приёмник отдаёт файл как есть, и ожидания ниже читаются дословно.
	wantCode(t, "TYPE I", e.Exec(ctx, s, "TYPE I"), FTPCodeCommandCompleted)
	fsys.mkFile("/old.txt", "старое содержимое")

	// STOR затирает: truncate происходит на открытии, до первой байты данных.
	d := e.Exec(ctx, s, "STOR /old.txt")
	wantCode(t, "STOR /old.txt", d, FTPCodeFileStatusOk)
	if d.Transfer == nil || d.Transfer.Kind != TransferStor || d.Transfer.Destination == nil {
		t.Fatalf("Transfer = %+v, want STOR с приёмником", d.Transfer)
	}
	if fsys.content("/old.txt") != "" {
		t.Errorf("STOR не затёр файл: %q", fsys.content("/old.txt"))
	}
	writeTransfer(t, d.Transfer, "новое\n")
	if got := fsys.content("/old.txt"); got != "новое\n" {
		t.Errorf("содержимое = %q, want затёртое новое", got)
	}
	if !fsys.lastWriter.closed {
		t.Error("приёмник передачи не закрыт: дескриптор утечёт")
	}
	if fsys.lastOpenWrite != "/old.txt" {
		t.Errorf("открыт %q, want /old.txt", fsys.lastOpenWrite)
	}

	// APPE дописывает вместо затирания (§4.1.2), и флаг открытия — append.
	withActiveData(s)
	d = e.Exec(ctx, s, "APPE /old.txt")
	wantCode(t, "APPE /old.txt", d, FTPCodeFileStatusOk)
	if !fsys.openedAppend {
		t.Error("APPE открыл файл не в режиме дозаписи")
	}
	writeTransfer(t, d.Transfer, "ещё\n")
	if got := fsys.content("/old.txt"); got != "новое\nещё\n" {
		t.Errorf("содержимое после APPE = %q", got)
	}
	withActiveData(s)
	d = e.Exec(ctx, s, "STOR /old.txt")
	if d.Transfer != nil {
		if d.Transfer.Kind != TransferStor {
			t.Errorf("Kind = %d, want STOR", d.Transfer.Kind)
		}
		if fsys.openedAppend {
			t.Error("STOR открыл файл в режиме дозаписи")
		}
		d.Transfer.Discard()
	}

	// Новый файл: stats догоняется на закрытии, иначе RETR увидит пустоту.
	withActiveData(s)
	writeTransfer(t, e.Exec(ctx, s, "STOR /new.txt").Transfer, "данные")
	if info, err := e.fs.Stat(ctx, "/new.txt"); err != nil || info.Size != int64(len("данные")) {
		t.Errorf("Stat после STOR = %+v, %v", info, err)
	}
}

// TestExecStoreASCII держит конвертацию концов строк на приёме: сетевой CRLF
// превращается в локальный перевод строки, и 150 успевает назвать режим ASCII.
func TestExecStoreASCII(t *testing.T) {
	prev := localEOL
	t.Cleanup(func() { localEOL = prev })
	localEOL = []byte("\n")

	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	withActiveData(s)

	d := e.Exec(ctx, s, "STOR /text.txt")
	wantCode(t, "STOR /text.txt", d, FTPCodeFileStatusOk)
	if got := d.Reply.Messages[0]; got != "Opening ASCII mode data connection for /text.txt" {
		t.Errorf("150 = %q", got)
	}
	writeTransfer(t, d.Transfer, "a\r\nb\rc\r")
	if got := fsys.content("/text.txt"); got != "a\nb\nc\n" {
		t.Errorf("в файле %q, want переводы в локальном виде", got)
	}
}

// TestExecStoreSequenceAndPermissions держатся два порядка проверок: без
// CanWrite — 550, без PORT/PASV — 503, и в обоих случаях файл не открыт.
// Последнее важно именно для STOR: открытие с truncate уничтожает содержимое,
// так что отказ обязан прозвучать до него.
func TestExecStoreSequenceAndPermissions(t *testing.T) {
	e, fsys, acc := newTestEngine(t)
	ctx := t.Context()

	acc.noWrite = map[string]bool{"ivan": true}
	s := newSession(t, e)
	mustLogin(t, e, s, "ivan", "se cret")
	if s.CanWrite {
		t.Fatal("учётка в noWrite, но CanWrite=true")
	}

	fsys.mkFile("/keep.txt", "не трогать")
	withActiveData(s)
	for _, line := range []string{"STOR /keep.txt", "APPE /keep.txt", "DELE /keep.txt", "MKD x", "RMD keep", "RNFR /keep.txt"} {
		wantCode(t, line, e.Exec(ctx, s, line), FTPCodeFileUnavailable)
	}
	// RNTO без пары — 503: переименовывать нечего, и права тут ни при чём.
	wantCode(t, "RNTO без RNFR", e.Exec(ctx, s, "RNTO /x"), FTPCodeIncorrectSequenceOfCommands)
	if fsys.lastOpenWrite != "" {
		t.Errorf("без прав на запись открыт файл %q", fsys.lastOpenWrite)
	}
	if got := fsys.content("/keep.txt"); got != "не трогать" {
		t.Errorf("отказ по правам испортил файл: %q", got)
	}
	// Чтение правами на запись не ограничено.
	wantCode(t, "RETR /keep.txt", e.Exec(ctx, s, "RETR /keep.txt"), FTPCodeFileStatusOk)

	// Те же команды с правами, но без канала данных.
	acc.noWrite = nil
	s2 := newSession(t, e)
	mustLogin(t, e, s2, "ivan", "se cret")
	if !s2.CanWrite {
		t.Fatal("после снятия noWrite CanWrite=false")
	}
	fsys.lastOpenWrite = ""
	wantCode(t, "STOR без PORT/PASV", e.Exec(ctx, s2, "STOR /keep.txt"), FTPCodeIncorrectSequenceOfCommands)
	wantCode(t, "APPE без PORT/PASV", e.Exec(ctx, s2, "APPE /keep.txt"), FTPCodeIncorrectSequenceOfCommands)
	if fsys.lastOpenWrite != "" {
		t.Errorf("файл %q открыт до проверки канала", fsys.lastOpenWrite)
	}
	if got := fsys.content("/keep.txt"); got != "не трогать" {
		t.Errorf("отказ 503 стёр файл: %q", got)
	}
	wantCode(t, "STOR", e.Exec(ctx, s2, "STOR"), FTPCodeSyntaxErrorInParameters)

	// Каталог под именем файла не затирается.
	fsys.mkDir("/adir")
	withActiveData(s2)
	wantCode(t, "STOR /adir", e.Exec(ctx, s2, "STOR /adir"), FTPCodeFileUnavailable)
	if fsys.lastOpenWrite != "" {
		t.Errorf("каталог открыт на запись: %q", fsys.lastOpenWrite)
	}

	// OpenWrite может отказать и сам (права ОС, пропавший родитель) — 550.
	fsys.openWriteErr = errNoSuchFile
	wantCode(t, "STOR с ошибкой открытия", e.Exec(ctx, s2, "STOR /gone/deep.txt"), FTPCodeFileUnavailable)
	fsys.openWriteErr = nil
}

func TestExecNLST(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	now := time.Now()
	// CWD требует Stat, поэтому каталог заводится mkDir, а содержимым
	// становится явно заданный список: формат выдачи проверяется именно он.
	fsys.mkDir("/x")
	fsys.dirs["/x"] = []filesystem.DirEntry{
		{Name: "sub dir", IsDir: true, Mode: 0o755, ModTime: now},
		{Name: "a.txt", Size: 5, Mode: 0o644, ModTime: now},
	}
	withActiveData(s)

	d := e.Exec(ctx, s, "NLST /x")
	wantCode(t, "NLST /x", d, FTPCodeFileStatusOk)
	if got := d.Reply.Messages[0]; got != "Opening ASCII mode data connection for name list" {
		t.Errorf("150 = %q", got)
	}
	if d.Transfer == nil || d.Transfer.Kind != TransferNlst {
		t.Fatalf("Transfer = %+v, want NLST", d.Transfer)
	}
	// §4.1.2: ровно «<имя> CRLF» на запись, без прав и размеров — в отличие от LIST.
	if got := readTransfer(t, d.Transfer); got != "sub dir\r\na.txt\r\n" {
		t.Errorf("NLST = %q, want имена построчно", got)
	}

	// Без аргумента — текущий каталог.
	wantCode(t, "CWD /x", e.Exec(ctx, s, "CWD /x"), FTPCodeFileActionCompleted)
	withActiveData(s)
	d = e.Exec(ctx, s, "NLST")
	wantCode(t, "NLST", d, FTPCodeFileStatusOk)
	if fsys.lastRead != "/x" {
		t.Errorf("NLST без аргумента читает %q, want /x", fsys.lastRead)
	}
	if d.Transfer != nil {
		d.Transfer.Discard()
	}

	wantCode(t, "NLST /gone", e.Exec(ctx, s, "NLST /gone"), FTPCodeFileUnavailable)
}

func TestExecDELE(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.mkFile("/a.txt", "x")
	wantCode(t, "DELE", e.Exec(ctx, s, "DELE"), FTPCodeSyntaxErrorInParameters)
	wantCode(t, "DELE /missing", e.Exec(ctx, s, "DELE /missing"), FTPCodeFileUnavailable)
	wantCode(t, "DELE /", e.Exec(ctx, s, "DELE /"), FTPCodeFileUnavailable)

	wantCode(t, "DELE /a.txt", e.Exec(ctx, s, "DELE /a.txt"), FTPCodeFileActionCompleted)
	if _, err := e.fs.Stat(ctx, "/a.txt"); err == nil {
		t.Error("файл остался после DELE")
	}

	// Каталог удаляет RMD, и только пустой: DELE не должен уметь сносить дерево.
	fsys.mkDir("/dir")
	wantCode(t, "DELE /dir", e.Exec(ctx, s, "DELE /dir"), FTPCodeFileUnavailable)

	fsys.mkFile("/b.txt", "y")
	fsys.removeErr = errNotDir
	wantCode(t, "DELE с ошибкой ОС", e.Exec(ctx, s, "DELE /b.txt"), FTPCodeFileUnavailable)
	fsys.removeErr = nil
}

func TestExecMKDRMD(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	wantCode(t, "MKD", e.Exec(ctx, s, "MKD"), FTPCodeSyntaxErrorInParameters)
	d := e.Exec(ctx, s, "MKD /new dir")
	wantCode(t, "MKD /new dir", d, FTPCodeDirectoryCreated)
	// 257 — путь в кавычках, как у PWD: клиент ищет конец поля по закрывающей.
	if got := d.Reply.Messages[0]; got != `"/new dir" created` {
		t.Errorf("257 = %q", got)
	}
	if info, err := e.fs.Stat(ctx, "/new dir"); err != nil || !info.IsDir {
		t.Errorf("каталог не создан: %+v, %v", info, err)
	}

	// Кавычка в имени удваивается, иначе клиент обрежет путь на середине.
	d = e.Exec(ctx, s, `MKD /q"x`)
	wantCode(t, `MKD /q"x`, d, FTPCodeDirectoryCreated)
	if got := d.Reply.Messages[0]; got != `"/q""x" created` {
		t.Errorf("257 с кавычкой = %q", got)
	}

	// Один уровень: вложенность создаётся двумя командами, не одной строкой пути.
	wantCode(t, "MKD /gone/deep", e.Exec(ctx, s, "MKD /gone/deep"), FTPCodeFileUnavailable)

	wantCode(t, "MKD /dup", e.Exec(ctx, s, "MKD /dup"), FTPCodeDirectoryCreated)
	wantCode(t, "MKD /dup повторно", e.Exec(ctx, s, "MKD /dup"), FTPCodeFileUnavailable)

	// RMD законен только над пустым каталогом.
	fsys.mkFile("/dup/inside", "x")
	wantCode(t, "RMD /dup непустого", e.Exec(ctx, s, "RMD /dup"), FTPCodeFileUnavailable)
	wantCode(t, "RMD файла", e.Exec(ctx, s, "RMD /dup/inside"), FTPCodeFileUnavailable)
	wantCode(t, "RMD", e.Exec(ctx, s, "RMD"), FTPCodeSyntaxErrorInParameters)
	wantCode(t, "DELE /dup/inside", e.Exec(ctx, s, "DELE /dup/inside"), FTPCodeFileActionCompleted)
	wantCode(t, "RMD /dup", e.Exec(ctx, s, "RMD /dup"), FTPCodeFileActionCompleted)
	if _, err := e.fs.Stat(ctx, "/dup"); err == nil {
		t.Error("каталог остался после RMD")
	}
	wantCode(t, "RMD /gone", e.Exec(ctx, s, "RMD /gone"), FTPCodeFileUnavailable)

	fsys.mkDir("/hard")
	fsys.rmdirErr = errNotEmpty
	wantCode(t, "RMD с ошибкой ОС", e.Exec(ctx, s, "RMD /hard"), FTPCodeFileUnavailable)
	fsys.rmdirErr = nil
}

func TestExecRename(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.mkFile("/src.txt", "содержимое")

	// Пара команд: без RNFR переименовывать нечего — это 503, а не 550.
	wantCode(t, "RNTO без RNFR", e.Exec(ctx, s, "RNTO /dst.txt"), FTPCodeIncorrectSequenceOfCommands)
	wantCode(t, "RNFR /missing", e.Exec(ctx, s, "RNFR /missing"), FTPCodeFileUnavailable)
	wantCode(t, "RNTO после отказа", e.Exec(ctx, s, "RNTO /dst.txt"), FTPCodeIncorrectSequenceOfCommands)
	wantCode(t, "RNFR", e.Exec(ctx, s, "RNFR"), FTPCodeSyntaxErrorInParameters)

	d := e.Exec(ctx, s, "RNFR /src.txt")
	wantCode(t, "RNFR /src.txt", d, FTPCodeFileActionPending)
	if s.RenameFrom != "/src.txt" {
		t.Errorf("RenameFrom = %q", s.RenameFrom)
	}

	// 501 проверяется до списания пары: переименование не начиналось, и
	// клиенту не надо заново указывать источник.
	wantCode(t, "RNTO без аргумента", e.Exec(ctx, s, "RNTO"), FTPCodeSyntaxErrorInParameters)
	if s.RenameFrom != "/src.txt" {
		t.Errorf("пара сброшена из-за синтаксической ошибки: %q", s.RenameFrom)
	}

	wantCode(t, "RNTO /dst.txt", e.Exec(ctx, s, "RNTO /dst.txt"), FTPCodeFileActionCompleted)
	if got := fsys.content("/dst.txt"); got != "содержимое" {
		t.Errorf("после переименования /dst.txt = %q", got)
	}
	if _, err := e.fs.Stat(ctx, "/src.txt"); err == nil {
		t.Error("старый путь жив после RNTO")
	}
	if s.RenameFrom != "" {
		t.Error("пара не израсходована: следующая RNTO переименует неизвестно что")
	}
	wantCode(t, "RNTO повторно", e.Exec(ctx, s, "RNTO /again.txt"), FTPCodeIncorrectSequenceOfCommands)

	// Пара живёт только между RNFR и RNTO (§4.1.1.9 «immediately followed»):
	// вставленная команда источник аннулирует, иначе отложенный RNTO переименовал
	// бы то, что клиент уже перестал иметь в виду.
	wantCode(t, "RNFR /dst.txt", e.Exec(ctx, s, "RNFR /dst.txt"), FTPCodeFileActionPending)
	wantCode(t, "NOOP между парой", e.Exec(ctx, s, "NOOP"), FTPCodeCommandCompleted)
	if s.RenameFrom != "" {
		t.Errorf("пара пережила вставленную команду: %q", s.RenameFrom)
	}
	wantCode(t, "RNTO после NOOP", e.Exec(ctx, s, "RNTO /never.txt"), FTPCodeIncorrectSequenceOfCommands)
	if _, err := e.fs.Stat(ctx, "/never.txt"); err == nil {
		t.Error("отложенное переименование всё-таки исполнилось")
	}

	// Вторая RNFR заменяет пару, а не дополняет её.
	fsys.mkFile("/one", "1")
	fsys.mkFile("/two", "2")
	wantCode(t, "RNFR /one", e.Exec(ctx, s, "RNFR /one"), FTPCodeFileActionPending)
	wantCode(t, "RNFR /two", e.Exec(ctx, s, "RNFR /two"), FTPCodeFileActionPending)
	wantCode(t, "RNTO /two-renamed", e.Exec(ctx, s, "RNTO /two-renamed"), FTPCodeFileActionCompleted)
	if fsys.content("/one") != "1" {
		t.Error("первый источник уехал вместо второго")
	}
	if fsys.content("/two") != "" {
		t.Error("источник остался после переименования")
	}

	// Ошибка Rename оставляет пару израсходованной: повторять её бессмысленно.
	fsys.renameErr = errExists
	wantCode(t, "RNFR /one", e.Exec(ctx, s, "RNFR /one"), FTPCodeFileActionPending)
	wantCode(t, "RNTO с ошибкой ОС", e.Exec(ctx, s, "RNTO /one"), FTPCodeFileUnavailable)
	if s.RenameFrom != "" {
		t.Error("пара не сброшена после ошибки")
	}
	fsys.renameErr = nil
}

// TestRunTransferBothDirections гоняет канал по-настоящему: исходящее направление
// (RETR) и входящее (STOR) одним и тем же кодом RunTransfer.
func TestRunTransferBothDirections(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	wantCode(t, "TYPE I", e.Exec(ctx, s, "TYPE I"), FTPCodeCommandCompleted)

	// Исходящая: клиент подключается к порту из 227 и читает до закрытия.
	fsys.mkFile("/out.bin", "payload")
	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	d := e.Exec(ctx, s, "RETR /out.bin")
	wantCode(t, "RETR /out.bin", d, FTPCodeFileStatusOk)

	client, err := net.Dial("tcp", net.JoinHostPort(s.Data.Ip.String(), strconv.Itoa(s.Data.Port)))
	if err != nil {
		t.Fatalf("dial пассивного канала: %v", err)
	}
	defer client.Close()

	res := e.RunTransfer(ctx, s, d.Transfer)
	if res.Status != TransferDone || res.Err != nil {
		t.Fatalf("RETR: %+v", res)
	}
	// Итог отдан — слот освобождается, как это делает транспорт после записи 226.
	d.Transfer.End()
	buf := make([]byte, 32)
	n, err := client.Read(buf)
	if err != nil || string(buf[:n]) != "payload" {
		t.Fatalf("по каналу пришло %q, %v", buf[:n], err)
	}
	// Канал закрыт сервером — финальный ответ 226 по §4.2.2 идёт после этого.
	if _, err := client.Read(buf); err == nil {
		t.Error("канал данных не закрыт после передачи")
	}

	// Входящая: то же состояние, но копируется в файл, а не из него.
	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	d = e.Exec(ctx, s, "STOR /in.bin")
	wantCode(t, "STOR /in.bin", d, FTPCodeFileStatusOk)

	client2, err := net.Dial("tcp", net.JoinHostPort(s.Data.Ip.String(), strconv.Itoa(s.Data.Port)))
	if err != nil {
		t.Fatalf("dial пассивного канала для STOR: %v", err)
	}
	defer client2.Close()
	if _, err := client2.Write([]byte("привет\n")); err != nil {
		t.Fatalf("запись в канал: %v", err)
	}
	// Без закрытия io.Copy ждал бы EOF до дедлайна канала.
	_ = client2.Close()

	res = e.RunTransfer(ctx, s, d.Transfer)
	if res.Status != TransferDone || res.Err != nil {
		t.Fatalf("STOR: %+v", res)
	}
	d.Transfer.End()
	if got := fsys.content("/in.bin"); got != "привет\n" {
		t.Errorf("принято %q, want привет\\n", got)
	}

	// PORT/PASV одноразовы: следующая передача обязана потребовать новый канал.
	wantCode(t, "RETR без нового канала", e.Exec(ctx, s, "RETR /out.bin"), FTPCodeIncorrectSequenceOfCommands)
}

// TestRunTransferNoSource: передача без источника и без приёмника — ошибка
// программы, а не клиента; она обязана ответить 451, а не упасть.
func TestRunTransferNoSource(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	withActiveData(s)

	res := e.RunTransfer(t.Context(), s, &Transfer{Kind: TransferRetr, Path: "/x"})
	if res.Status != TransferLocalError {
		t.Errorf("status = %d, want TransferLocalError", res.Status)
	}
	wantCodes(t, "итог передачи без источника",
		e.CompleteTransfer(t.Context(), s, res), FTPCodeFileUnavailableLocal)
}

// TestTransferDiscard закрывает файлы, когда транспорт не сумел отдать 150:
// иначе открытый под STOR дескриптор останется висеть до конца сессии.
func TestTransferDiscard(t *testing.T) {
	src := &closeReader{r: strings.NewReader("x")}
	dst := &closeWriter{}

	(&Transfer{Source: src, Destination: dst}).Discard()

	if !src.closed || !dst.closed {
		t.Errorf("Discard: source=%v destination=%v, want оба закрыты", src.closed, dst.closed)
	}
	(&Transfer{}).Discard()
}
