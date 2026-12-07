package engine

import (
	"net"
	"strings"
	"testing"
)

func TestSessionResolve(t *testing.T) {
	tests := []struct {
		dir  string
		arg  string
		want string
	}{
		{"/", "x", "/x"},
		{"/", "/x", "/x"},
		{"/", "a/b", "/a/b"},
		{"/", ".", "/"},
		{"/", "..", "/"},
		// Побег за корень гасится формой пути: над «/» ничего нет (RFC 2577).
		{"/", "../../etc/passwd", "/etc/passwd"},
		{"/", "/../../etc", "/etc"},
		{"/", "a/../../b", "/b"},
		{"/", "a/", "/a"},
		{"/", "a//b", "/a/b"},
		{"/", "", "/"},
		{"/", " ", "/ "},
		{"/", "/a/../b", "/b"},
		{"/tmp", "../etc", "/etc"},
		{"/tmp", "", "/tmp"},
		// Пробелы внутри имени — часть имени, а не разделитель.
		{"/my dir", "sub dir", "/my dir/sub dir"},
		{"/my dir", "..", "/"},
		{"/a b/c", "..", "/a b"},
	}

	for _, tt := range tests {
		s := &Session{Dir: tt.dir}
		if got := s.resolve(tt.arg); got != tt.want {
			t.Errorf("Dir=%q resolve(%q) = %q, want %q", tt.dir, tt.arg, got, tt.want)
		}
	}
}

// TestSessionResolveStaysUnderRoot — инвариант, который держит chroot: после
// любой формы аргумента путь абсолютный и без «..».
func TestSessionResolveStaysUnderRoot(t *testing.T) {
	args := []string{
		"", ".", "..", "../..", "./..", "/..", "//..", "a/../..", "/a/../../..",
		"..\\..\\windows", "/./../x", "x/", ".. /", ".. /..",
	}
	for _, dir := range []string{"/", "/a", "/a b/c d"} {
		s := &Session{Dir: dir}
		for _, arg := range args {
			got := s.resolve(arg)
			if !strings.HasPrefix(got, "/") {
				t.Errorf("Dir=%q resolve(%q) = %q: не абсолютный", dir, arg, got)
			}
			for _, part := range strings.Split(got, "/") {
				if part == ".." {
					t.Errorf("Dir=%q resolve(%q) = %q: остался переход наверх", dir, arg, got)
				}
			}
		}
	}
}

func TestSessionRealPath(t *testing.T) {
	tests := []struct {
		home string
		dir  string
		want string
	}{
		{"", "/", "/"},
		{"", "/a b/c", "/a b/c"},
		{"u1", "/", "u1"},
		{"u1", "/x.txt", "u1/x.txt"},
		{"/srv/u1", "/a b", "/srv/u1/a b"},
		// Границу держит нормализация Dir, а не Home: «..» до склейки уже съеден
		// resolve'ом, так что наружу уходит путь внутри дома, а не над ним.
		{"u1", "/../../etc", "u1/etc"},
	}

	for _, tt := range tests {
		s := &Session{Home: tt.home, Dir: tt.dir}
		if got := s.realPath(s.resolve("")); got != tt.want {
			t.Errorf("Home=%q Dir=%q realPath = %q, want %q", tt.home, tt.dir, got, tt.want)
		}
	}
}

func TestOpenSessionDefaults(t *testing.T) {
	e, _, _ := newTestEngine(t)

	s := e.OpenSession("127.0.0.1:21", "127.0.0.1:50000")
	if s.Dir != "/" {
		t.Errorf("Dir = %q, want %q", s.Dir, "/")
	}
	if s.Repr.Type != 'A' || s.Repr.Mode != 'S' || s.Repr.Stru != 'F' {
		t.Errorf("Repr = %+v, want A/S/F", s.Repr)
	}
	if s.Auth != AuthNone {
		t.Errorf("Auth = %d, want AuthNone", s.Auth)
	}
	if !s.Local.Equal(net.ParseIP("127.0.0.1")) {
		t.Errorf("Local = %v, want 127.0.0.1 (адрес без порта)", s.Local)
	}
	if s.Remote != "127.0.0.1:50000" {
		t.Errorf("Remote = %q", s.Remote)
	}
	if s.Data != nil {
		t.Errorf("Data = %+v, want nil", s.Data)
	}
	if s.ID == "" {
		t.Error("ID пуст: соединения неразличимы в журнале")
	}
	if other := e.OpenSession("127.0.0.1:21", "127.0.0.1:50001"); other.ID == s.ID {
		t.Errorf("ID повторяется: %q", s.ID)
	}
}

func TestSessionCloseData(t *testing.T) {
	tcpLn := mustTCPListener(t)
	defer tcpLn.Close() // на случай провала до CloseData

	s := &Session{}
	s.setListener(tcpLn)
	s.Data = &DataEndpoint{Mode: DataPassive, Port: 1234}

	s.CloseData()

	if s.Data != nil {
		t.Errorf("Data = %+v, want nil после CloseData", s.Data)
	}
	if s.listener != nil {
		t.Error("listener остался в сессии")
	}
	// Сокет действительно закрыт: Accept обязан вернуться сразу с ошибкой.
	if c, err := tcpLn.Accept(); err == nil {
		_ = c.Close()
		t.Error("Accept на закрытом listener'е не вернул ошибку")
	}

	// Повторный вызов не паникует: транспорт зовёт CloseData и по окончании
	// передачи, и при разрыве соединения.
	s.CloseData()
}

// TestSessionListenerReplaced проверяет, что второй PASV (или PORT) не оставляет
// прежний сокет слушающим.
func TestSessionListenerReplaced(t *testing.T) {
	first := mustTCPListener(t)
	second := mustTCPListener(t)
	defer second.Close()

	s := &Session{}
	s.setListener(first)
	s.setListener(second)

	if c, err := first.Accept(); err == nil {
		_ = c.Close()
		t.Error("первый listener не закрыт при замене")
	}
	if s.listener != second {
		t.Error("listener не заменён")
	}

	s.setListener(nil)
	if s.listener != nil {
		t.Error("listener не сброшен")
	}
}

func mustTCPListener(t *testing.T) *net.TCPListener {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("нет loopback: %v", err)
	}
	tcpLn, ok := ln.(*net.TCPListener)
	if !ok {
		_ = ln.Close()
		t.Fatalf("unexpected listener type %T", ln)
	}
	return tcpLn
}
