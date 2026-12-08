package protocol

import "testing"

// TestStripTelnetIAC — RFC 854 разрешает телеНет-команды в управляющем потоке,
// RFC 959 требует от FTP-сервера их игнорировать. Проверка идёт по формам
// команд, а не по «вырезать все 0xFF»: IAC IAC — это литеральный байт 0xFF, и
// подподряд может содержать CR и LF, которые иначе разорвали бы кадр.
func TestStripTelnetIAC(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"без теленет", "USER ivan\r\n", "USER ivan\r\n"},
		{"пусто", "", ""},
		{"WILL до команды", "\xff\xfb\x01USER ivan\r\n", "USER ivan\r\n"},
		{"DO в середине", "CWD /a\xff\xfd\x1fb\r\n", "CWD /ab\r\n"},
		{"несколько опций", "\xff\xfb\x1f\xff\xfd\x18PASS x\r\n", "PASS x\r\n"},
		{"двухбайтная GA", "NOOP\xff\xf9\r\n", "NOOP\r\n"},
		{"двухбайтная IP", "NOOP\xff\xf4", "NOOP"},
		// Экранированный IAC остаётся байтом 0xFF: он часть данных, а не команда.
		{"литеральный 0xFF", "CWD a\xff\xffb\r\n", "CWD a\xffb\r\n"},
		{
			"подподряд с CRLF внутри",
			"USER \xff\xfa\x01\x0d\x0a\xff\xf0admin\r\n",
			"USER admin\r\n",
		},
		{"оборванный IAC в конце", "USER admin\xff", "USER admin"},
		{"оборванный подподряд", "USER \xff\xfa\x01x", "USER "},
	}

	for _, tt := range tests {
		if got := StripTelnetIAC(tt.in); got != tt.want {
			t.Errorf("%s: StripTelnetIAC(%q) = %q, want %q", tt.name, tt.in, got, tt.want)
		}
	}
}
