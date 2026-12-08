package engine

import (
	"strings"
	"testing"
)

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
