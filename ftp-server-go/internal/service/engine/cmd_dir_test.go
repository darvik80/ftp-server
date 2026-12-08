package engine

import (
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"ftp-server-go/internal/service/engine/filesystem"
)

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

func TestExecCWD(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.mkDir("/my dir")
	fsys.mkDir("/my dir/sub dir")
	fsys.stats["/plain"] = filesystem.FileInfo{Name: "plain", IsDir: false}

	// Путь с пробелом доходит до filesystem целиком — до правки parseCommand
	// сюда прилетало «/my» + «dir».
	d := e.Exec(ctx, s, "CWD /my dir")
	wantCode(t, "CWD /my dir", d, FTPCodeFileActionCompleted)
	if fsys.lastStat != "/my dir" {
		t.Errorf("Stat(%q), want %q", fsys.lastStat, "/my dir")
	}
	if s.Dir != "/my dir" {
		t.Errorf("Dir = %q, want %q", s.Dir, "/my dir")
	}
	if !slices.Equal(d.Reply.Messages, []string{`"/my dir" is the current directory`}) {
		t.Errorf("CWD messages = %q", d.Reply.Messages)
	}

	wantCode(t, "CWD sub dir", e.Exec(ctx, s, "CWD sub dir"), FTPCodeFileActionCompleted)
	if fsys.lastStat != "/my dir/sub dir" {
		t.Errorf("относительный путь: Stat(%q), want %q", fsys.lastStat, "/my dir/sub dir")
	}
	if s.Dir != "/my dir/sub dir" {
		t.Errorf("Dir = %q", s.Dir)
	}
}

func TestExecCWDErrors(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.stats["/plain"] = filesystem.FileInfo{Name: "plain", IsDir: false}

	t.Run("нет такого каталога", func(t *testing.T) {
		before := s.Dir
		wantCode(t, "CWD /missing", e.Exec(ctx, s, "CWD /missing"), FTPCodeFileUnavailable)
		if s.Dir != before {
			t.Errorf("Dir изменён на %q после отказа", s.Dir)
		}
	})

	t.Run("это не каталог", func(t *testing.T) {
		d := e.Exec(ctx, s, "CWD /plain")
		wantCode(t, "CWD /plain", d, FTPCodeFileUnavailable)
		if !slices.Contains(d.Reply.Messages, "/plain is not a directory") {
			t.Errorf("messages = %q, want разбор «не каталог»", d.Reply.Messages)
		}
	})

	t.Run("без аргумента", func(t *testing.T) {
		wantCode(t, "CWD", e.Exec(ctx, s, "CWD"), FTPCodeSyntaxErrorInParameters)
	})

	t.Run("побег за корень гасится", func(t *testing.T) {
		// /etc в фиктивном дереве нет, поэтому 550 — но важно, что filesystem
		// получил путь внутри корня, а не ../.. над ним.
		wantCode(t, "CWD /../../etc", e.Exec(ctx, s, "CWD /../../etc"), FTPCodeFileUnavailable)
		if fsys.lastStat != "/etc" {
			t.Errorf("Stat(%q), want %q", fsys.lastStat, "/etc")
		}
		if strings.Contains(fsys.lastStat, "..") {
			t.Errorf("в filesystem ушёл переход наверх: %q", fsys.lastStat)
		}
		wantCode(t, "CWD /", e.Exec(ctx, s, "CWD /"), FTPCodeFileActionCompleted)
		wantCode(t, "CWD ../../..", e.Exec(ctx, s, "CWD ../../.."), FTPCodeFileActionCompleted)
		if s.Dir != "/" {
			t.Errorf("Dir = %q, want /", s.Dir)
		}
	})
}

func TestExecCDUP(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.mkDir("/a/b")
	wantCode(t, "CWD /a/b", e.Exec(ctx, s, "CWD /a/b"), FTPCodeFileActionCompleted)
	wantCode(t, "CDUP", e.Exec(ctx, s, "CDUP"), FTPCodeFileActionCompleted)
	if s.Dir != "/a" {
		t.Errorf("Dir = %q, want /a", s.Dir)
	}
	wantCode(t, "CDUP", e.Exec(ctx, s, "CDUP"), FTPCodeFileActionCompleted)
	if s.Dir != "/" {
		t.Errorf("Dir = %q, want /", s.Dir)
	}
	// Наверху CDUP остаётся в корне и не считает это ошибкой.
	wantCode(t, "CDUP", e.Exec(ctx, s, "CDUP"), FTPCodeFileActionCompleted)
	if s.Dir != "/" {
		t.Errorf("Dir = %q, want /", s.Dir)
	}
	wantCode(t, "CDUP x", e.Exec(ctx, s, "CDUP x"), FTPCodeSyntaxErrorInParameters)
}

func TestExecPWD(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	d := e.Exec(ctx, s, "PWD")
	wantCode(t, "PWD", d, FTPCodeDirectoryCreated)
	// 257 отдаётся как `257 "<dir>" <commentary>`: без ограничительных кавычек
	// клиент возьмёт всю строку как путь.
	if !slices.Equal(d.Reply.Messages, []string{`"/" is current directory`}) {
		t.Errorf("PWD messages = %q", d.Reply.Messages)
	}

	fsys.mkDir(`/a"b`)
	wantCode(t, `CWD /a"b`, e.Exec(ctx, s, `CWD /a"b`), FTPCodeFileActionCompleted)
	d = e.Exec(ctx, s, "PWD")
	if !slices.Equal(d.Reply.Messages, []string{`"/a""b" is current directory`}) {
		t.Errorf("PWD при кавычке в имени = %q, want удвоенная кавычка", d.Reply.Messages)
	}

	wantCode(t, "PWD x", e.Exec(ctx, s, "PWD x"), FTPCodeSyntaxErrorInParameters)
}

func TestExecLIST(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	now := time.Now()
	entries := []filesystem.DirEntry{
		{Name: "sub dir", IsDir: true, Mode: 0o755, ModTime: now},
		{Name: "a.txt", Size: 5, Mode: 0o644, ModTime: now},
	}
	fsys.dirs["/x"] = entries
	fsys.dirs["/a b"] = entries
	// PORT задаёт только адрес: сокет поднимется на передаче, не на команде.
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}

	d := e.Exec(ctx, s, "LIST /x")
	// 150, а не 225: передача ещё не началась (§4.2.2 для LIST держит 125/150).
	wantCode(t, "LIST /x", d, FTPCodeFileStatusOk)
	if d.Transfer == nil {
		t.Fatal("LIST без Transfer: транспорт не отправит итог передачи")
	}
	if d.Transfer.Kind != TransferList {
		t.Errorf("Kind = %d, want TransferList", d.Transfer.Kind)
	}
	if d.Transfer.Path != "/x" {
		t.Errorf("Path = %q, want /x", d.Transfer.Path)
	}
	if fsys.lastRead != "/x" {
		t.Errorf("ReadDir(%q), want /x", fsys.lastRead)
	}

	out := readAll(t, d.Transfer.Source)
	lines := strings.Split(strings.TrimSuffix(out, "\r\n"), "\r\n")
	if len(lines) != 2 {
		t.Fatalf("LIST отдал %d строк, want 2: %q", len(lines), out)
	}
	if !strings.HasPrefix(lines[0], "drwxr-xr-x 1 ftp ftp 0 ") || !strings.HasSuffix(lines[0], " sub dir") {
		t.Errorf("строка каталога = %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "-rw-r--r-- 1 ftp ftp 5 ") || !strings.HasSuffix(lines[1], " a.txt") {
		t.Errorf("строка файла = %q", lines[1])
	}

	// Листинг прочитан до конца, слот передачи освобождён — как после финального
	// ответа транспорта. Без этого следующая команда ждала бы завершившейся передачи.
	d.Transfer.End()

	// Имя каталога с пробелом: путь до filesystem доходит целиком.
	d = e.Exec(ctx, s, "LIST /a b")
	wantCode(t, "LIST /a b", d, FTPCodeFileStatusOk)
	if fsys.lastRead != "/a b" {
		t.Errorf("ReadDir(%q), want %q", fsys.lastRead, "/a b")
	}
	if d.Transfer == nil || d.Transfer.Path != "/a b" {
		t.Errorf("Transfer = %+v, want путь %q", d.Transfer, "/a b")
	}
	_ = d.Transfer.Source.Close()
}

func TestExecLISTWithoutArgument(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.mkDir("/here")
	fsys.dirs["/here"] = []filesystem.DirEntry{{Name: "f", Size: 1, Mode: 0o644, ModTime: time.Now()}}
	wantCode(t, "CWD /here", e.Exec(ctx, s, "CWD /here"), FTPCodeFileActionCompleted)
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}

	d := e.Exec(ctx, s, "LIST")
	wantCode(t, "LIST", d, FTPCodeFileStatusOk)
	if fsys.lastRead != "/here" {
		t.Errorf("LIST без аргумента прочитал %q, want текущий каталог", fsys.lastRead)
	}
	if d.Transfer == nil {
		t.Fatal("Transfer nil")
	}
	if strings.TrimSpace(readAll(t, d.Transfer.Source)) == "" {
		t.Error("пустой каталог отрисован пустой строкой, want запись f")
	}
}

func TestExecLISTErrors(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}

	fsys.readErr = errNoSuchFile
	d := e.Exec(ctx, s, "LIST /gone")
	wantCode(t, "LIST /gone", d, FTPCodeFileUnavailable)
	if d.Transfer != nil {
		t.Error("Transfer при отказе ReadDir: клиент будет ждать канал данных")
	}
}
