package engine

import (
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"ftp-server-go/internal/service/engine/filesystem"
)

func TestGreet(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)

	r := e.Greet(s)
	if r.Code != FTPCodeServiceReady {
		t.Errorf("Greet code = %d, want 220", r.Code)
	}
}

// TestExecBeforeAuth фиксирует handshake, который делают FileZilla и WinSCP до
// входа: SYST, FEAT, OPTS UTF8 ON. Ни одна из этих команд не должна требовать
// учётной записи.
func TestExecBeforeAuth(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	tests := []struct {
		line string
		want FtpCode
	}{
		{"SYST", FTPCodeSystemType},
		{"FEAT", FTPCodeSystemStatus},
		{"OPTS UTF8 ON", FTPCodeCommandCompleted},
		{"TYPE I", FTPCodeCommandCompleted},
		{"MODE S", FTPCodeCommandCompleted},
		{"STRU F", FTPCodeCommandCompleted},
		{"NOOP", FTPCodeCommandCompleted},
		{"HELP", FTPCodeHelpMessage},
		// До входа эти команды закрыты учётной записью, а не отсутствием
		// реализации: §4.2.2 даёт им 530, а 502 зарезервирован под «сервер
		// знает команду, но не делает её».
		{"PWD", FTPCodeLoginIncorrect},
		{"LIST", FTPCodeLoginIncorrect},
		{"CWD /", FTPCodeLoginIncorrect},
		{"PORT 127,0,0,1,8,0", FTPCodeLoginIncorrect},
	}

	for _, tt := range tests {
		wantCode(t, tt.line, e.Exec(ctx, s, tt.line), tt.want)
	}
}

func TestExecSYST(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	d := e.Exec(ctx, s, "SYST")
	if d.Reply.Code != FTPCodeSystemType {
		t.Fatalf("SYST code = %d, want 215", d.Reply.Code)
	}
	// «UNIX Type: L8» — обещание формата LIST: клиенты по этому слову выбирают,
	// как разбирать строки каталога.
	if !slices.Equal(d.Reply.Messages, []string{"UNIX Type: L8"}) {
		t.Errorf("SYST messages = %q", d.Reply.Messages)
	}
	if len(d.Reply.Body) != 0 {
		t.Errorf("SYST body = %q, want пусто", d.Reply.Body)
	}
	// Хвостовой пробел не превращает команду без параметров в ошибку аргумента.
	wantCode(t, "SYST ", e.Exec(ctx, s, "SYST "), FTPCodeSystemType)
	wantCode(t, "SYST x", e.Exec(ctx, s, "SYST x"), FTPCodeSyntaxErrorInParameters)
}

func TestExecFEAT(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	d := e.Exec(ctx, s, "FEAT")
	if d.Reply.Code != FTPCodeSystemStatus {
		t.Fatalf("FEAT code = %d, want 211", d.Reply.Code)
	}
	// В списке только реально поддержанное: SIZE без обработчика клиенту
	// обещать нельзя.
	if !slices.Equal(d.Reply.Body, []string{"UTF8"}) {
		t.Errorf("FEAT body = %q, want [UTF8]", d.Reply.Body)
	}
	for _, name := range d.Reply.Body {
		if name == "OPTS" || name == "FEAT" {
			t.Errorf("FEAT перечисляет %q: RFC 2389 §3.2 этого не требует, а клиенты спотыкаются", name)
		}
	}
	wantCode(t, "FEAT x", e.Exec(ctx, s, "FEAT x"), FTPCodeSyntaxErrorInParameters)
}

func TestExecTYPE(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	tests := []struct {
		line string
		want FtpCode
		typ  byte
	}{
		{"TYPE I", FTPCodeCommandCompleted, 'I'},
		{"TYPE A", FTPCodeCommandCompleted, 'A'},
		{"type a", FTPCodeCommandCompleted, 'A'},
		{"TYPE i", FTPCodeCommandCompleted, 'I'},
		// Разделитель полей — один или несколько <SP> (§2.2, §4.1.2).
		{"TYPE  I", FTPCodeCommandCompleted, 'I'},
		{"TYPE A N", FTPCodeCommandCompleted, 'A'},
		{"TYPE   A   N", FTPCodeCommandCompleted, 'A'},
		// Формат с управлением кареткой требует работы с байтами канала.
		{"TYPE A T", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE A C", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE E", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE L 8", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE X", FTPCodeCommandNotImplementedForParameter, 'A'},
		// Синтаксис правильный, поля лишние; у IMAGE второго поля нет вовсе.
		// Отказ не трогает Repr: тип остаётся тем, что был до команды.
		{"TYPE I X", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE A N T", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE ", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE   ", FTPCodeSyntaxErrorInParameters, 'A'},
	}

	for _, tt := range tests {
		wantCode(t, tt.line, e.Exec(ctx, s, tt.line), tt.want)
		if s.Repr.Type != tt.typ {
			t.Errorf("после %q Repr.Type = %q, want %q", tt.line, s.Repr.Type, tt.typ)
		}
	}
}

func TestExecMODESTRU(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	tests := []struct {
		line string
		want FtpCode
		mode byte
		stru byte
	}{
		{"MODE S", FTPCodeCommandCompleted, 'S', 'F'},
		{"MODE  S", FTPCodeCommandCompleted, 'S', 'F'},
		{"MODE s", FTPCodeCommandCompleted, 'S', 'F'},
		{"MODE B", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"MODE C", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"MODE", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
		// Два поля там, где §5.3.2 задаёт одно.
		{"MODE S S", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
		{"STRU F", FTPCodeCommandCompleted, 'S', 'F'},
		{"STRU  F", FTPCodeCommandCompleted, 'S', 'F'},
		{"STRU R", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"STRU P", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"STRU", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
		{"STRU F F", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
	}

	for _, tt := range tests {
		wantCode(t, tt.line, e.Exec(ctx, s, tt.line), tt.want)
		if s.Repr.Mode != tt.mode || s.Repr.Stru != tt.stru {
			t.Errorf("после %q Repr = %+v, want mode %q stru %q", tt.line, s.Repr, tt.mode, tt.stru)
		}
	}
}

func TestExecOPTS(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	d := e.Exec(ctx, s, "OPTS UTF8 ON")
	if d.Reply.Code != FTPCodeCommandCompleted {
		t.Fatalf("OPTS UTF8 ON code = %d, want 200", d.Reply.Code)
	}

	tests := []struct {
		line string
		want FtpCode
	}{
		{"opts utf8 on", FTPCodeCommandCompleted},
		{"OPTS  UTF8  ON", FTPCodeCommandCompleted},
		// OFF дать нечем: сервер всегда в UTF-8. 200 был бы ложью, а opts-bad
		// по RFC 2389 §4 — это 451/501, но не 504.
		{"OPTS UTF8 OFF", FTPCodeSyntaxErrorInParameters},
		{"OPTS UTF8", FTPCodeSyntaxErrorInParameters},
		{"OPTS MLST type;size", FTPCodeSyntaxErrorInParameters},
		{"OPTS", FTPCodeSyntaxErrorInParameters},
		{"OPTS ", FTPCodeSyntaxErrorInParameters},
	}

	for _, tt := range tests {
		wantCode(t, tt.line, e.Exec(ctx, s, tt.line), tt.want)
	}
}

func TestExecUserPass(t *testing.T) {
	e, _, acc := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	d := e.Exec(ctx, s, "USER ivan")
	wantCode(t, "USER ivan", d, FTPCodeNameUserAccepted)
	if s.Auth != AuthNeedPass {
		t.Errorf("Auth = %d, want AuthNeedPass", s.Auth)
	}
	if s.LastCommand != "USER" {
		t.Errorf("LastCommand = %q, want USER", s.LastCommand)
	}

	// Пароль с пробелом доходит целиком — именно это резал старый разбор.
	wantCode(t, "PASS se cret", e.Exec(ctx, s, "PASS se cret"), FTPCodeUserLoggedIn)
	if acc.lastUser != "ivan" || acc.lastPass != "se cret" {
		t.Errorf("Authenticate(%q, %q), want ivan, %q", acc.lastUser, acc.lastPass, "se cret")
	}
	if s.Auth != AuthOK {
		t.Errorf("Auth = %d, want AuthOK", s.Auth)
	}
	// Снимок учётки живёт в сессии, а не перечитывается на каждой команде.
	if !s.CanWrite {
		t.Error("CanWrite не снят с учётки")
	}

	wantCode(t, "NOOP", e.Exec(ctx, s, "NOOP"), FTPCodeCommandCompleted)
	wantCode(t, "QUIT", e.Exec(ctx, s, "QUIT"), FTPCodeServiceClosing)
}

func TestExecUserKeepsSpaces(t *testing.T) {
	e, _, acc := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	// Всё после первого <SP> — имя пользователя. Совместная форма
	// «USER name pass» (§4.1.2) этим не поддерживается: второе поле уедет в
	// имя, а не в пароль.
	if code := e.Exec(ctx, s, "USER iv an").Reply.Code; code != FTPCodeNameUserAccepted {
		t.Fatalf("USER iv an: code %d, want 331", code)
	}
	if s.User != "iv an" {
		t.Errorf("User = %q, want %q", s.User, "iv an")
	}
	wantCode(t, "PASS hunter2", e.Exec(ctx, s, "PASS hunter2"), FTPCodeLoginIncorrect)
	if acc.lastUser != "iv an" {
		t.Errorf("Authenticate вызвана для %q, want %q", acc.lastUser, "iv an")
	}
}

func TestExecAuthErrors(t *testing.T) {
	e, _, _ := newTestEngine(t)
	ctx := t.Context()

	t.Run("PASS без USER", func(t *testing.T) {
		s := newSession(t, e)
		wantCode(t, "PASS x", e.Exec(ctx, s, "PASS x"), FTPCodeIncorrectSequenceOfCommands)
		if s.Auth != AuthNone {
			t.Errorf("Auth = %d, want AuthNone", s.Auth)
		}
	})

	t.Run("неверный пароль", func(t *testing.T) {
		s := newSession(t, e)
		wantCode(t, "USER bob", e.Exec(ctx, s, "USER bob"), FTPCodeNameUserAccepted)
		wantCode(t, "PASS wrong", e.Exec(ctx, s, "PASS wrong"), FTPCodeLoginIncorrect)
		if s.Auth != AuthNeedPass {
			t.Errorf("Auth = %d после отказа, want AuthNeedPass", s.Auth)
		}
		// Повтор разрешён: клиент не обязан обрывать соединение.
		wantCode(t, "PASS hunter2", e.Exec(ctx, s, "PASS hunter2"), FTPCodeUserLoggedIn)
	})

	t.Run("неизвестный пользователь", func(t *testing.T) {
		s := newSession(t, e)
		wantCode(t, "USER ghost", e.Exec(ctx, s, "USER ghost"), FTPCodeNameUserAccepted)
		wantCode(t, "PASS x", e.Exec(ctx, s, "PASS x"), FTPCodeLoginIncorrect)
	})

	t.Run("пустой аргумент", func(t *testing.T) {
		s := newSession(t, e)
		// 501 по §4.2.2: USER распознан, отсутствует аргумент.
		wantCode(t, "USER", e.Exec(ctx, s, "USER"), FTPCodeSyntaxErrorInParameters)
	})
}

func TestExecQuitNeedsNoLogin(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)

	d := e.Exec(t.Context(), s, "QUIT")
	wantCode(t, "QUIT", d, FTPCodeServiceClosing)
	if !d.Close {
		t.Error("QUIT не поставил Decision.Close: транспорт останется в цикле чтения")
	}
	wantCode(t, "QUIT x", e.Exec(t.Context(), s, "QUIT x"), FTPCodeSyntaxErrorInParameters)
}

// TestExecUnknownCommand различает два отказа по §4.2.2: слово, которого в FTP
// нет, — 500 «command unrecognized», а команда протокола без реализации — 502
// «command not implemented». Клиент читает первую цифру иначе: 502 означает, что
// повторять команду на этом сервере бессмысленно, 500 — что строка испорчена.
func TestExecUnknownCommand(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	for _, line := range []string{"FOO", "SITE CHMOD 644 f", "XCMD", "USERX ivan"} {
		d := e.Exec(ctx, s, line)
		if d.Reply.Code != FTPCodeSyntaxErrorCommandNotRecognized {
			t.Errorf("Exec(%q) code = %d, want 500", line, d.Reply.Code)
		}
		if d.Transfer != nil {
			t.Errorf("Exec(%q): передача у нераспознанной команды", line)
		}
	}

	for _, line := range []string{"STOU", "MLSD", "REST 100", "ACCT x", "SIZE a.txt"} {
		d := e.Exec(ctx, s, line)
		if d.Reply.Code != FTPCodeCommandNotImplemented {
			t.Errorf("Exec(%q) code = %d, want 502", line, d.Reply.Code)
		}
	}
}

// TestExecUnimplementedNeedsLogin: команды из списка «знаем, но не делаем» тоже
// требуют учётной записи, и 530 идёт раньше 502 — иначе сервер выдаёт порядок
// проверок, по которому клиент не отличает «войди» от «эта команда не нужна».
func TestExecUnimplementedNeedsLogin(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	for _, line := range []string{"STOU", "MLSD", "ABOR", "REST 100", "SIZE a.txt"} {
		wantCode(t, line, e.Exec(ctx, s, line), FTPCodeLoginIncorrect)
	}

	// Команды входа и справки доступны без учётной записи и без 530.
	for _, line := range []string{"SYST", "QUIT x"} {
		d := e.Exec(ctx, s, line)
		if d.Reply.Code == FTPCodeLoginIncorrect {
			t.Errorf("Exec(%q) ответил 530 без входа", line)
		}
	}
}

// TestExecAuthGate: файловые команды закрыты до входа и отвечают 530 (§4.2.2
// «not logged in»), а не 502 — движок обязан различать отсутствие учётной
// записи и отсутствие реализации.
func TestExecAuthGate(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	fsys.dirs["/x"] = []filesystem.DirEntry{{Name: "a", IsDir: false, Mode: 0o644}}
	fsys.stats["/x"] = filesystem.FileInfo{IsDir: true}
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}

	for _, line := range []string{"LIST /x", "CWD /x", "CDUP", "PWD", "PASV", "NLST /x", "RETR x", "STOR b", "APPE b", "DELE b", "MKD new", "RMD x", "RNFR x", "RNTO y"} {
		wantCode(t, line, e.Exec(ctx, s, line), FTPCodeLoginIncorrect)
		if fsys.lastRead != "" || fsys.lastStat != "" || fsys.lastOpenRead != "" || fsys.lastOpenWrite != "" {
			t.Fatalf("%q дошла до filesystem без входа", line)
		}
	}

	mustLogin(t, e, s, "ivan", "se cret")
	wantCode(t, "PWD", e.Exec(ctx, s, "PWD"), FTPCodeDirectoryCreated)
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

// TestExecTransferRequiresDataEndpoint — 503 «bad sequence»: PORT/PASV нет, и
// передача не начата, но вторую строку ответа транспорт всё равно ждёт бы.
func TestExecTransferRequiresDataEndpoint(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.dirs["/x"] = []filesystem.DirEntry{{Name: "a", Size: 1, Mode: 0o644, ModTime: time.Now()}}

	d := e.Exec(ctx, s, "LIST /x")
	wantCode(t, "LIST /x без PORT/PASV", d, FTPCodeIncorrectSequenceOfCommands)
	if d.Transfer != nil {
		t.Error("Transfer остался в решении: транспорт полез бы в закрытый канал")
	}
	if d.Close {
		t.Error("ошибка последовательности не должна закрывать соединение")
	}

	// Тот же путь с PORT проходит: проверка только про наличие канала.
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}
	d = e.Exec(ctx, s, "LIST /x")
	wantCode(t, "LIST /x с PORT", d, FTPCodeFileStatusOk)
	if d.Transfer != nil {
		_ = d.Transfer.Source.Close()
	}
}

func TestTransferCloseFiles(t *testing.T) {
	src := &closeReader{r: strings.NewReader("x")}
	dst := &closeWriter{}

	(&Transfer{Source: src, Destination: dst}).closeFiles()

	if !src.closed || !dst.closed {
		t.Errorf("closeFiles: source=%v destination=%v, want оба закрыты", src.closed, dst.closed)
	}

	// Частичная передача (только чтение) не должна паниковать на nil.
	(&Transfer{Source: &closeReader{r: strings.NewReader("y")}}).closeFiles()
	(&Transfer{}).closeFiles()
}

func TestCompleteTransferCodes(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	tests := []struct {
		status TransferStatus
		want   []FtpCode
	}{
		{TransferDone, []FtpCode{FTPCodeDataConnectionClosed}},
		{TransferConnFailed, []FtpCode{FTPCodeDataConnectionUnavailable}},
		// Обрыв без ABOR — одно 426: клиенту нечего подтверждать.
		{TransferAborted, []FtpCode{FTPCodeConnectionClosed}},
		{TransferLocalError, []FtpCode{FTPCodeFileUnavailableLocal}},
	}

	for _, tt := range tests {
		rs := e.CompleteTransfer(ctx, s, TransferResult{Status: tt.status})
		if len(rs) != len(tt.want) {
			t.Fatalf("CompleteTransfer(%d) = %d ответа, want %d", tt.status, len(rs), len(tt.want))
		}
		for i, r := range rs {
			if r.Code != tt.want[i] {
				t.Errorf("CompleteTransfer(%d)[%d] code = %d, want %d", tt.status, i, r.Code, tt.want[i])
			}
		}
	}
}

func TestCloseSessionReasons(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)

	// Таймаут простоя и остановка процесса: сервер закрывает соединение сам, значит 421.
	for _, reason := range []CloseReason{CloseIdle, CloseShutdown} {
		if r := e.CloseSession(s, reason); r.Code != FTPCodeServiceUnavailable {
			t.Errorf("CloseSession(%d) code = %d, want 421", reason, r.Code)
		}
	}
	// CloseClient и CloseQuit до транспорта не доходят: в первом случае клиент
	// сам оборвал соединение, во втором 221 уже ушёл из Exec. Движок отвечает им
	// 221, хотя docs/architecture.md обещает нулевой код как «не писать в сокет»;
	// проверки в транспорте нет — держим фактическое поведение.
	for _, reason := range []CloseReason{CloseClient, CloseQuit} {
		if r := e.CloseSession(s, reason); r.Code != FTPCodeServiceClosing {
			t.Errorf("CloseSession(%d) code = %d, want 221", reason, r.Code)
		}
	}
}

func readAll(t *testing.T, r io.ReadCloser) string {
	t.Helper()
	defer r.Close()

	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("чтение источника передачи: %v", err)
	}
	return string(b)
}

func TestNormalizeHome(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"/", ""},
		{"u1", "u1"},
		{"/u1", "u1"},
		{"u1/", "u1"},
		{"/u1//sub", "u1/sub"},
		{"./u1", "u1"},
		// Побег гасится ведущим слэшем в Clean: «..» над корнем не существует,
		// поэтому hostile home сужает видимость внутри корня, а не расширяет её.
		{"../secret", "secret"},
		{"../../etc/passwd", "etc/passwd"},
		{"u1/../../x", "x"},
		{"c:/windows", "c:/windows"},
	}

	for _, tt := range tests {
		if got := normalizeHome(tt.in); got != tt.want {
			t.Errorf("normalizeHome(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestExecPASSHomeBoundsView: Home учётки — префикс внутри корня filesystem.
// Клиент видит «/», а наружу уходит «home/…»; побег из дома невозможен и
// снаружи, и самой строкой дома в базе.
func TestExecPASSHomeBoundsView(t *testing.T) {
	e, _, acc := newTestEngine(t)
	acc.home = "u1"
	s := newSession(t, e)
	ctx := t.Context()

	mustLogin(t, e, s, "ivan", "se cret")
	if s.Home != "u1" {
		t.Fatalf("Home = %q, want u1", s.Home)
	}
	if got := s.realPath("/"); got != "u1" {
		t.Errorf("realPath(/) = %q, want u1", got)
	}
	if got := s.realPath("/sub/file.txt"); got != "u1/sub/file.txt" {
		t.Errorf("realPath = %q, want u1/sub/file.txt", got)
	}

	wantCode(t, "PWD", e.Exec(ctx, s, "PWD"), FTPCodeDirectoryCreated)
	if s.Dir != "/" {
		t.Errorf("Dir = %q, want /: клиент не должен видеть home в FTP-пути", s.Dir)
	}

	// Побег из дома гасится так же, как побег из корня.
	wantCode(t, "CWD /../../etc", e.Exec(ctx, s, "CWD /../../etc"), FTPCodeFileUnavailable)
	if strings.Contains(s.realPath(s.Dir), "..") {
		t.Errorf("realPath(%q) = %q содержит побег", s.Dir, s.realPath(s.Dir))
	}
}

func TestExecPASSHostileHomeStaysInsideRoot(t *testing.T) {
	e, _, acc := newTestEngine(t)
	acc.home = "../../../etc"
	s := newSession(t, e)

	mustLogin(t, e, s, "ivan", "se cret")
	if s.Home != "etc" {
		t.Fatalf("Home = %q, want etc: строка в базе не должна раздвигать видимость", s.Home)
	}
	if got := s.realPath("/passwd"); got != "etc/passwd" {
		t.Errorf("realPath = %q, want etc/passwd", got)
	}
}
