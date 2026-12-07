package engine

import (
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
		{" ", " ", nil},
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
