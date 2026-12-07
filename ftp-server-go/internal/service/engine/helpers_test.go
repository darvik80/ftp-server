package engine

import (
	"context"
	"errors"
	"ftp-server-go/internal/service/engine/account"
	"ftp-server-go/internal/service/engine/filesystem"
	"io"
	"net"
	"path"
	"testing"
	"time"
)

// errNotImplemented отсекает методы filesystem, которых в этом шаге нет: тесты
// не должны молча проходить по пути, который ещё не написан.
var errNotImplemented = errors.New("not implemented at this step")

var errNoSuchFile = errors.New("no such file or directory")

// fakeFS отвечает на Stat и ReadDir из памяти и запоминает полученный путь. Так
// видно и границу chroot, и то, что путь с пробелом дошёл целиком.
type fakeFS struct {
	stats map[string]filesystem.FileInfo
	dirs  map[string][]filesystem.DirEntry

	lastStat string
	lastRead string
	statErr  error
	readErr  error
}

func (f *fakeFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return nil, errNotImplemented
}

func (f *fakeFS) OpenWrite(context.Context, string, bool) (io.WriteCloser, error) {
	return nil, errNotImplemented
}

func (f *fakeFS) Remove(context.Context, string) error { return errNotImplemented }

func (f *fakeFS) Rename(context.Context, string, string) error { return errNotImplemented }

func (f *fakeFS) Mkdir(context.Context, string) error { return errNotImplemented }

func (f *fakeFS) Rmdir(context.Context, string) error { return errNotImplemented }

func (f *fakeFS) Stat(_ context.Context, p string) (filesystem.FileInfo, error) {
	f.lastStat = p
	if f.statErr != nil {
		return filesystem.FileInfo{}, f.statErr
	}
	info, ok := f.stats[p]
	if !ok {
		return filesystem.FileInfo{}, errNoSuchFile
	}
	return info, nil
}

func (f *fakeFS) ReadDir(_ context.Context, p string) ([]filesystem.DirEntry, error) {
	f.lastRead = p
	if f.readErr != nil {
		return nil, f.readErr
	}
	entries, ok := f.dirs[p]
	if !ok {
		return nil, errNoSuchFile
	}
	return entries, nil
}

// mkDir регистрирует каталог и всех его родителей: в настоящей файловой системе
// CWD /a/b невозможен без /a, и CDUP должен находить родителя, не требуя от
// теста расставлять ancestors вручную.
func (f *fakeFS) mkDir(p string) {
	for cur := path.Clean(p); ; cur = path.Dir(cur) {
		f.stats[cur] = filesystem.FileInfo{Name: cur, IsDir: true}
		if _, ok := f.dirs[cur]; !ok {
			f.dirs[cur] = []filesystem.DirEntry{}
		}
		if cur == "/" {
			break
		}
	}
}

// fakeAccounts проверяет пароль посимвольно: «пароль с пробелом» — как раз то,
// что ломал старый разбор команды.
type fakeAccounts struct {
	users map[string]string
	home  string

	lastUser string
	lastPass string
}

func (a *fakeAccounts) Register(context.Context, string, string, string) error {
	return errNotImplemented
}

func (a *fakeAccounts) Exists(_ context.Context, username string) (bool, error) {
	_, ok := a.users[username]
	return ok, nil
}

func (a *fakeAccounts) Authenticate(_ context.Context, username, password string) (*account.Account, error) {
	a.lastUser, a.lastPass = username, password

	want, ok := a.users[username]
	if !ok {
		return nil, account.ErrUserNotFound
	}
	if password != want {
		return nil, account.ErrAuthFailed
	}

	return &account.Account{
		Username: username,
		Home:     a.home,
		CanWrite: true,
		CanRead:  true,
		CanList:  true,
	}, nil
}

// newTestEngine собирает движок напрямую, минуя config: порты и корень здесь не
// нужны, а зависить от файла конфигурации в юнит-тестах движка незачем.
func newTestEngine(t *testing.T) (*defEngine, *fakeFS, *fakeAccounts) {
	t.Helper()

	fsys := &fakeFS{
		stats: map[string]filesystem.FileInfo{"/": {Name: "/", IsDir: true}},
		dirs:  map[string][]filesystem.DirEntry{"/": {}},
	}
	acc := &fakeAccounts{users: map[string]string{"ivan": "se cret", "bob": "hunter2"}}

	e := &defEngine{
		cmd:           map[string]FtpHandler{},
		authCmd:       map[string]FtpHandler{},
		acc:           acc,
		fs:            fsys,
		ip:            net.ParseIP("127.0.0.1"),
		dialTimeout:   2 * time.Second,
		acceptTimeout: 2 * time.Second,
		ioTimeout:     2 * time.Second,
	}
	e.RegisterCommands()

	return e, fsys, acc
}

func newSession(t *testing.T, e *defEngine) *Session {
	t.Helper()

	s := e.OpenSession("127.0.0.1:21", "127.0.0.1:50000")
	t.Cleanup(s.CloseData)

	return s
}

func mustLogin(t *testing.T, e *defEngine, s *Session, user, pass string) {
	t.Helper()

	if code := e.Exec(t.Context(), s, "USER "+user).Reply.Code; code != FTPCodeNameUserAccepted {
		t.Fatalf("USER %q: code %d, want 331", user, code)
	}
	if code := e.Exec(t.Context(), s, "PASS "+pass).Reply.Code; code != FTPCodeUserLoggedIn {
		t.Fatalf("PASS: code %d, want 230", code)
	}
}

// wantCode проверяет код ответа и печатает строку команды, а не только коды:
// без неё в таблице непонятно, на каком именно случае разошлось.
func wantCode(t *testing.T, line string, d Decision, want FtpCode) {
	t.Helper()

	if d.Reply.Code != want {
		t.Errorf("Exec(%q): code %d %v, want %d", line, d.Reply.Code, d.Reply.Messages, want)
	}
}

// closeReader и closeWriter дают увидеть закрытие файлов передачи: утечки
// дескрипторов иначе не обнаружить из теста.
type closeReader struct {
	r      io.Reader
	closed bool
}

func (c *closeReader) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *closeReader) Close() error               { c.closed = true; return nil }

type closeWriter struct {
	w      io.Writer
	closed bool
}

func (c *closeWriter) Write(p []byte) (int, error) {
	if c.w == nil {
		return len(p), nil
	}
	return c.w.Write(p)
}
func (c *closeWriter) Close() error { c.closed = true; return nil }
