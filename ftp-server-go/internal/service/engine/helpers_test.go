package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"path"
	"strings"
	"testing"
	"time"

	"ftp-server-go/internal/service/engine/account"
	"ftp-server-go/internal/service/engine/filesystem"
)

var errNotImplemented = errors.New("not implemented at this step")

var errNoSuchFile = errors.New("no such file or directory")

var (
	errExists   = errors.New("entry already exists")
	errNotDir   = errors.New("not a directory")
	errNotEmpty = errors.New("directory not empty")
)

// memFile — содержимое файла в памяти fakeFS. Хранится указателем, чтобы
// отсечь truncate в момент открытия: настоящий O_TRUNC стирает байты до первой
// записи, и тест «503 не должен испортить файл» иначе был бы пустым.
type memFile struct{ data []byte }

// fakeFS — файловая система в памяти: Stat/ReadDir из карт, OpenRead/OpenWrite/
// Remove/Rename/Mkdir/Rmdir работают с теми же картами. Запоминает последний
// дескриптор, чтобы видеть и границу chroot, и то, что файл закрыт.
//
// Родительские списки каталогов (dirs) синхронизируются вручную: формат LIST в
// тестах задаётся явно, и автогенерация записей только мешала бы читать ожидания.
type fakeFS struct {
	stats map[string]filesystem.FileInfo
	dirs  map[string][]filesystem.DirEntry
	files map[string]*memFile

	lastStat string
	lastRead string
	statErr  error
	readErr  error

	lastOpenRead  string
	lastOpenWrite string
	openedAppend  bool
	lastReader    *closeReader
	lastWriter    *fakeWrite
	openReadErr   error
	openWriteErr  error
	removeErr     error
	renameErr     error
	mkdirErr      error
	rmdirErr      error
}

// key приводит путь к одному виду в картах памяти: движок отдаёт filesystem
// аргументы и «/x» (Home пуст), и «sub/x» (Home задан), а памяти теста нужен
// один ключ. lastStat и lastOpenRead запоминаются до нормализации — именно по
// ним проверяется, что побег из Home погасился.
func key(p string) string { return path.Clean("/" + p) }

func (f *fakeFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	f.lastOpenRead = p
	if f.openReadErr != nil {
		return nil, f.openReadErr
	}
	file, ok := f.files[key(p)]
	if !ok {
		return nil, errNoSuchFile
	}

	r := &closeReader{r: bytes.NewReader(file.data)}
	f.lastReader = r

	return r, nil
}

func (f *fakeFS) OpenWrite(_ context.Context, p string, appendMode bool) (io.WriteCloser, error) {
	f.lastOpenWrite, f.openedAppend = p, appendMode
	if f.openWriteErr != nil {
		return nil, f.openWriteErr
	}

	p = key(p)
	file, ok := f.files[p]
	if !ok {
		file = &memFile{}
		f.files[p] = file
	}
	if !appendMode {
		file.data = nil
	}
	f.registerFileSize(p, file)

	w := &fakeWrite{file: file, parent: f, path: p}
	f.lastWriter = w

	return w, nil
}

// registerFileSize держит размер в stats: тестам не надо обновлять его руками
// после каждой записи, и Stat после STOR показывает те же байты, что и files.
func (f *fakeFS) registerFileSize(p string, file *memFile) {
	info, ok := f.stats[p]
	if !ok || info.IsDir {
		return
	}
	info.Size = int64(len(file.data))
	f.stats[p] = info
}

func (f *fakeFS) Remove(_ context.Context, p string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	p = key(p)
	if _, ok := f.files[p]; !ok {
		return errNoSuchFile
	}
	delete(f.files, p)
	delete(f.stats, p)

	return nil
}

func (f *fakeFS) Rename(_ context.Context, from, to string) error {
	if f.renameErr != nil {
		return f.renameErr
	}
	from, to = key(from), key(to)

	moved := false
	if file, ok := f.files[from]; ok {
		delete(f.files, from)
		f.files[to] = file
		moved = true
	}
	// Переименование каталога: префикс переписывается во всех трёх картах,
	// иначе дети останутся висеть под старым путём.
	for k, info := range f.stats {
		if rest, ok := cutPath(k, from); ok {
			delete(f.stats, k)
			f.stats[to+rest] = info
			moved = true
		}
	}
	for k, entries := range f.dirs {
		if rest, ok := cutPath(k, from); ok {
			delete(f.dirs, k)
			f.dirs[to+rest] = entries
			moved = true
		}
	}
	if !moved {
		return errNoSuchFile
	}
	delete(f.stats, from)
	if file, ok := f.files[to]; ok {
		f.registerFileSize(to, file)
	}

	return nil
}

// cutPath отделяет «остаток» пути от родителя: «/a/b» относительно «/a» — «/b».
func cutPath(p, base string) (string, bool) {
	if p == base {
		return "", true
	}
	if strings.HasPrefix(p, base+"/") {
		return p[len(base):], true
	}

	return "", false
}

func (f *fakeFS) Mkdir(_ context.Context, p string) error {
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	p = key(p)
	if _, ok := f.stats[p]; ok {
		return errExists
	}
	// Один уровень, как у os.Mkdir: без существующего родителя создание
	// отказывает, и тест «MKD /gone/deep» проверяет именно это.
	if _, ok := f.stats[path.Dir(p)]; !ok {
		return errNoSuchFile
	}
	f.stats[p] = filesystem.FileInfo{Name: p, IsDir: true}
	f.dirs[p] = []filesystem.DirEntry{}

	return nil
}

func (f *fakeFS) Rmdir(_ context.Context, p string) error {
	if f.rmdirErr != nil {
		return f.rmdirErr
	}
	p = key(p)
	info, ok := f.stats[p]
	if !ok {
		return errNoSuchFile
	}
	if !info.IsDir {
		return errNotDir
	}
	// Пустота проверяется по дочерним ключам, а не по dirs: списки каталогов в
	// тестах задают вручную ради формата LIST, и полагаться на них было бы
	// случайно.
	if f.hasChild(p) {
		return errNotEmpty
	}
	delete(f.stats, p)
	delete(f.dirs, p)

	return nil
}

// hasChild — есть ли под каталогом хоть одна запись.
func (f *fakeFS) hasChild(p string) bool {
	prefix := strings.TrimSuffix(key(p), "/") + "/"
	for k := range f.stats {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}

	return false
}

func (f *fakeFS) Stat(_ context.Context, p string) (filesystem.FileInfo, error) {
	f.lastStat = p
	if f.statErr != nil {
		return filesystem.FileInfo{}, f.statErr
	}
	info, ok := f.stats[key(p)]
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
	entries, ok := f.dirs[key(p)]
	if !ok {
		return nil, errNoSuchFile
	}

	return entries, nil
}

// fakeWrite — приёмник STOR/APPE. Пишет прямо в memFile (как настоящий файл:
// байты видны до закрытия) и в Close заводит запись в stats, чтобы RETR после
// STOR видел тот же размер, что и содержимое.
type fakeWrite struct {
	file   *memFile
	parent *fakeFS
	path   string
	closed bool
}

func (w *fakeWrite) Write(p []byte) (int, error) {
	w.file.data = append(w.file.data, p...)

	return len(p), nil
}

func (w *fakeWrite) Close() error {
	w.closed = true
	if _, ok := w.parent.stats[w.path]; !ok {
		w.parent.stats[w.path] = filesystem.FileInfo{Name: w.path}
	}
	w.parent.registerFileSize(w.path, w.file)

	return nil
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

// mkFile заводит файл со содержимым и его родительские каталоги: RETR и STOR
// проверяют и Stat, и открытие, так что одного stats недостаточно.
func (f *fakeFS) mkFile(p, content string) {
	p = key(p)
	f.mkDir(path.Dir(p))
	f.files[p] = &memFile{data: []byte(content)}
	f.stats[p] = filesystem.FileInfo{Name: p, Size: int64(len(content))}
}

// content возвращает содержимое файла или пустую строку, если его нет: проверка
// результата STOR/APPE не должна тонуть в проверке наличия ключа.
func (f *fakeFS) content(p string) string {
	file, ok := f.files[key(p)]
	if !ok {
		return ""
	}

	return string(file.data)
}

// fakeAccounts проверяет пароль посимвольно: «пароль с пробелом» — как раз то,
// что ломал старый разбор команды.
type fakeAccounts struct {
	users map[string]string
	home  string
	// noWrite — пользователи только на чтение: команды записи обязаны отвечать
	// 550 до обращения к файловой системе.
	noWrite map[string]bool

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
		CanWrite: !a.noWrite[username],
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
		files: map[string]*memFile{},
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

// readTransfer вычитывает источник передачи до конца и закрывает его: тест видит
// и байты (то есть конвертацию концов строк), и освобождение дескриптора. Концом
// передачи считается и освобождение слота — то же, что делает транспорт после
// финального ответа; без него следующая команда ждала бы бы переноса.
func readTransfer(t *testing.T, tr *Transfer) string {
	t.Helper()

	if tr == nil || tr.Source == nil {
		t.Fatal("в решении нет источника передачи")
	}
	b, err := io.ReadAll(tr.Source)
	if err != nil {
		t.Fatalf("чтение источника: %v", err)
	}
	if err := tr.Source.Close(); err != nil {
		t.Fatalf("закрытие источника: %v", err)
	}
	tr.End()

	return string(b)
}

// writeTransfer скармливает приёмнику передачи строку и закрывает его — то же,
// что делает транспорт после открытий канала данных, включая слот передачи.
func writeTransfer(t *testing.T, tr *Transfer, data string) {
	t.Helper()

	if tr == nil || tr.Destination == nil {
		t.Fatal("в решении нет приёмника передачи")
	}
	if _, err := io.WriteString(tr.Destination, data); err != nil {
		t.Fatalf("запись в приёмник: %v", err)
	}
	if err := tr.Destination.Close(); err != nil {
		t.Fatalf("закрытие приёмника: %v", err)
	}
	tr.End()
}

// wantCode проверяет код ответа и печатает строку команды, а не только коды:
// без неё в таблице непонятно, на каком именно случае разошлось.
func wantCode(t *testing.T, line string, d Decision, want FtpCode) {
	t.Helper()

	if d.Reply.Code != want {
		t.Errorf("Exec(%q): code %d %v, want %d", line, d.Reply.Code, d.Reply.Messages, want)
	}
}

// wantCodes проверяет итог передачи — коды и их порядок: §4.1.2 требует от
// прерванной по ABOR копии пару «426» + «226», и один только набор кодов этого не
// отличит.
func wantCodes(t *testing.T, line string, got []Reply, want ...FtpCode) {
	t.Helper()

	codes := make([]FtpCode, len(got))
	for i, r := range got {
		codes[i] = r.Code
	}
	if len(codes) != len(want) {
		t.Fatalf("%s: ответы %v, want %v", line, codes, want)
	}
	for i, c := range codes {
		if c != want[i] {
			t.Errorf("%s: ответ [%d] = %d, want %d", line, i, c, want[i])
		}
	}
}

// closeReader и closeWriter дают увидеть закрытие файлов передачи: утечки
// дескрипторов иначе не обнаружить из теста.
type closeReader struct {
	r      io.Reader
	closed bool
}

func (c *closeReader) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *closeReader) Close() error { c.closed = true; return nil }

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

func readAll(t *testing.T, r io.ReadCloser) string {
	t.Helper()
	defer r.Close()

	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("чтение источника передачи: %v", err)
	}
	return string(b)
}

// withActiveData делает вид, что PORT отправлен: сокет подключается только на
// передаче, поэтому для проверки кодов достаточно адреса.
func withActiveData(s *Session) {
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}
}
