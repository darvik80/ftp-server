package engine

import (
	"ftp-server-go/internal/service/engine/filesystem"
	"slices"
	"testing"
)

// TestParseCommand держит контракт разбора: код до первого <SP>, остаток — один
// аргумент целиком (RFC 959 §2.2, RFC 2640 §3.1). Строки с пробелами внутри
// аргумента — то, на чём старый Split резал пароль и путь.
func TestParseCommand(t *testing.T) {
	tests := []struct {
		line string
		want string
		args []string
	}{
		{"USER ivan", "USER", []string{"ivan"}},
		{"user ivan", "USER", []string{"ivan"}},
		{"PaSs hunter2", "PASS", []string{"hunter2"}},
		{"PASS se cret", "PASS", []string{"se cret"}},
		{"CWD /my dir/sub", "CWD", []string{"/my dir/sub"}},
		{"LIST /a b c", "LIST", []string{"/a b c"}},
		{"RETR archive tar.gz", "RETR", []string{"archive tar.gz"}},
		{"SYST", "SYST", nil},
		{"NOOP", "NOOP", nil},
		// Хвостовой пробел — не аргумент: «SYST » читается как «SYST», иначе
		// команда без параметров отвечала бы 501 на пустом аргументе.
		{"SYST ", "SYST", nil},
		// Второй пробел уже остаётся частью остатка: по RFC 2640 §3.1 ровно один
		// <SP> отделяет команду от аргумента, так что «LIST  » — это путь из
		// одного пробела, а не пустой аргумент. Проверяем как есть, а не как
		// удобно: клиенты так не пишут, а «подружить» можно одной проверкой.
		{"LIST  ", "LIST", []string{" "}},
		{"", "", nil},
		// Строка из одного пробела: разделитель найден на нулевой позиции,
		// остаток пуст — значит кода нет и аргумента нет. exec отвечает 500.
		{" ", "", nil},
		// Лишний разделитель остаётся частью остатка: поля извлекает команда.
		{"TYPE  I", "TYPE", []string{" I"}},
		{"OPTS  UTF8  ON", "OPTS", []string{" UTF8  ON"}},
		{"FOO bar baz", "FOO", []string{"bar baz"}},
		// TAB разделителем не является: по §4.1.2 кадр отделяется <SP>.
		{"TYPE\tI", "TYPE\tI", nil},
	}

	e := &defEngine{}
	for _, tt := range tests {
		got, args := e.parseCommand(tt.line)
		if got != tt.want {
			t.Errorf("parseCommand(%q) code = %q, want %q", tt.line, got, tt.want)
		}
		if !slices.Equal(args, tt.args) {
			t.Errorf("parseCommand(%q) args = %q, want %q", tt.line, args, tt.args)
		}
	}
}

func TestWords(t *testing.T) {
	tests := []struct {
		args []string
		want []string
	}{
		{nil, nil},
		{[]string{"A"}, []string{"A"}},
		{[]string{"A N"}, []string{"A", "N"}},
		// Разделитель — один или несколько <SP> (§2.2), Fields глотает и крайние.
		{[]string{" A  N "}, []string{"A", "N"}},
		{[]string{"UTF8 ON"}, []string{"UTF8", "ON"}},
		{[]string{"127,0,0,1,1,220"}, []string{"127,0,0,1,1,220"}},
		{[]string{""}, nil},
		{[]string{"   "}, nil},
	}

	for _, tt := range tests {
		if got := words(tt.args); !slices.Equal(got, tt.want) {
			t.Errorf("words(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
}

// TestUnescape2640 — расколдовывание путей RFC 2640 §2.2. Одиночный CR и NUL вне
// пары отклоняются вместе с кадром: вырезать байт молча значит отдать клиенту
// не тот путь, о котором он просил.
func TestUnescape2640(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"USER ivan", "USER ivan", true},
		{"CWD /обычный путь", "CWD /обычный путь", true},
		// <CR><NUL> — настоящий CR внутри имени.
		{"CWD a\r\x00b", "CWD a\rb", true},
		{"CWD \r\x00\r\x00", "CWD \r\r", true},
		// Одиночные управляющие байты.
		{"CWD a\rb", "", false},
		{"CWD a\x00b", "", false},
		{"CWD a\x00", "", false},
		// Оборванная пару в конце строки: CR без NUL — не экранирование.
		{"CWD abc\r", "", false},
	}

	for _, tt := range tests {
		got, ok := unescape2640(tt.in)
		if ok != tt.ok || got != tt.want {
			t.Errorf("unescape2640(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

// TestExecRejectsStrayControlBytes: кадр с NUL не доходит до обработчика и
// сбрасывает последовательность команд, чтобы за ним не прошёл PASS.
func TestExecRejectsStrayControlBytes(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	wantCode(t, "USER iv\x00an", e.Exec(ctx, s, "USER iv\x00an"), FTPCodeSyntaxErrorCommandNotRecognized)
	if s.User != "" {
		t.Errorf("User = %q после отклонённого кадра, want пусто", s.User)
	}
	if s.LastCommand != "" {
		t.Errorf("LastCommand = %q, want пусто: испорченный кадр не должен оставлять след в последовательности", s.LastCommand)
	}
	// Состояние входа не сдвинулось, поэтому PASS без USER по-прежнему 503.
	wantCode(t, "PASS se cret", e.Exec(ctx, s, "PASS se cret"), FTPCodeIncorrectSequenceOfCommands)
}

// TestExecCRNULInPath — экранированный CR должен дойти до filesystem как часть
// имени, а не разбить команду.
func TestExecCRNULInPath(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.stats["/a\rb"] = filesystem.FileInfo{Name: "a\rb", IsDir: true}
	wantCode(t, "CWD a\r\x00b", e.Exec(ctx, s, "CWD a\r\x00b"), FTPCodeFileActionCompleted)
	if s.Dir != "/a\rb" {
		t.Errorf("Dir = %q, want %q", s.Dir, "/a\rb")
	}
}
