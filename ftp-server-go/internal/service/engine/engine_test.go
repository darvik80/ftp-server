package engine

import (
	"net"
	"testing"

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
