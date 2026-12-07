package filesystem

import (
	"context"
	"errors"
	"fmt"
	"ftp-server-go/internal/config"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type FileInfo struct {
	Name        string
	Size        int64
	Permissions string
	IsDir       bool
}

type DirEntry struct {
	Name    string
	IsDir   bool
	IsLink  bool
	Target  string // только для IsLink
	Size    int64
	ModTime time.Time
	Mode    os.FileMode
}

type Filesystem interface {
	OpenRead(ctx context.Context, path string) (io.ReadCloser, error)
	OpenWrite(ctx context.Context, path string, append bool) (io.WriteCloser, error)
	Stat(ctx context.Context, path string) (FileInfo, error)
	Remove(ctx context.Context, path string) error
	Rename(ctx context.Context, from, to string) error

	Mkdir(ctx context.Context, path string) error
	Rmdir(ctx context.Context, path string) error
	ReadDir(ctx context.Context, path string) ([]DirEntry, error)
}

// ErrPathOutsideRoot — путь вылезает за корень. Возвращается до обращения к
// диску, чтобы вызывающий код отвечал 550, а не 425.
var ErrPathOutsideRoot = errors.New("path is outside the root")

type filesystem struct {
	root string
}

// New поднимает корень и создаёт его: сервер без каталога отвечает 550 на любую
// команду, и отличить «администратор не настроил root» от «файла нет» по
// ответу клиенту невозможно.
func New(cfg *config.Config) (Filesystem, error) {
	root, err := filepath.Abs(filepath.Clean(cfg.Filesystem.Root))
	if err != nil {
		return nil, fmt.Errorf("resolve root: %w", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("create root %q: %w", root, err)
	}

	// Каноническая форма корня: сим links и монтирования в пути корня должны
	// быть развёрнуты до сравнения, иначе проверка границы сравнивает две
	// разные записи одного каталога.
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}

	return &filesystem{root: root}, nil
}

// resolve переводит путь команды в путь на диске и проверяет границу.
// Контainment обязан быть здесь, а не в движке: у filesystem несколько
// вызывающих, и одна забытая проверка в новом обработчике означает побег из
// chroot, который RFC 2577 требует как обязательное ограничение FTP-сервера.
func (f *filesystem) resolve(rel string) (string, error) {
	full := filepath.Join(f.root, filepath.FromSlash(rel))
	if !isUnder(f.root, full) {
		return "", fmt.Errorf("%w: %q", ErrPathOutsideRoot, rel)
	}

	// Сим link внутри корня может смотреть наружу, поэтому проверяется
	// настоящий путь. Отсутствующего файла это не касается: OpenWrite и Mkdir
	// работают с именами, которых ещё нет на диске.
	real, err := filepath.EvalSymlinks(full)
	switch {
	case err == nil:
		if !isUnder(f.root, real) {
			return "", fmt.Errorf("%w: %q", ErrPathOutsideRoot, rel)
		}
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("resolve %q: %w", rel, err)
	}

	return full, nil
}

// isUnder проверяет, что путь лежит внутри корня. Регистр игнорируется там, где
// его игнорирует файловая система (Windows, «C:» и «c:» — один том): иначе
// законный путь отклоняется только из-за буквы в конфигурации.
func isUnder(root, full string) bool {
	if len(full) < len(root) {
		return false
	}

	head, tail := full[:len(root)], full[len(root):]
	if !samePath(root, head) {
		return false
	}
	// «D:\ftp» не является предком «D:\ftp2».
	return tail == "" || strings.HasPrefix(tail, string(filepath.Separator))
}

func samePath(a, b string) bool {
	if filepath.Separator == '\\' {
		return strings.EqualFold(a, b)
	}

	return a == b
}

func (f *filesystem) OpenRead(ctx context.Context, path string) (io.ReadCloser, error) {
	fullPath, err := f.resolve(path)
	if err != nil {
		return nil, err
	}

	file, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}

	return file, nil
}

func (f *filesystem) OpenWrite(ctx context.Context, path string, append bool) (io.WriteCloser, error) {
	fullPath, err := f.resolve(path)
	if err != nil {
		return nil, err
	}

	// Файл создаётся, если его нет: STOR пишет заново, APPE дописывает.
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if append {
		flags = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	}

	file, err := os.OpenFile(fullPath, flags, 0o644)
	if err != nil {
		return nil, err
	}

	return file, nil
}

func (f *filesystem) Stat(ctx context.Context, path string) (FileInfo, error) {
	fullPath, err := f.resolve(path)
	if err != nil {
		return FileInfo{}, err
	}

	file, err := os.Stat(fullPath)
	if err != nil {
		return FileInfo{}, err
	}

	return FileInfo{
		Name:        file.Name(),
		Permissions: file.Mode().String(),
		Size:        file.Size(),
		IsDir:       file.IsDir(),
	}, nil
}

func (f *filesystem) Remove(ctx context.Context, path string) error {
	fullPath, err := f.resolve(path)
	if err != nil {
		return err
	}

	return os.Remove(fullPath)
}

func (f *filesystem) Rename(ctx context.Context, from, to string) error {
	fullPathFrom, err := f.resolve(from)
	if err != nil {
		return err
	}
	fullPathTo, err := f.resolve(to)
	if err != nil {
		return err
	}

	return os.Rename(fullPathFrom, fullPathTo)
}

func (f *filesystem) ReadDir(ctx context.Context, path string) ([]DirEntry, error) {
	fullPath, err := f.resolve(path)
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(fullPath)
	if err != nil {
		return nil, err
	}

	de := make([]DirEntry, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		typ := entry.Type()
		d := DirEntry{
			Name:    entry.Name(),
			IsDir:   typ.IsDir(),
			IsLink:  typ&fs.ModeSymlink != 0,
			Size:    info.Size(),
			ModTime: info.ModTime(),
			Mode:    info.Mode(),
		}
		if d.IsLink {
			if target, err := os.Readlink(filepath.Join(fullPath, d.Name)); err == nil {
				d.Target = target
			}
		}
		de = append(de, d)
	}

	return de, nil
}

func (f *filesystem) Mkdir(ctx context.Context, path string) error {
	fullPath, err := f.resolve(path)
	if err != nil {
		return err
	}

	return os.Mkdir(fullPath, 0755)
}

// Rmdir удаляет один каталог и не трогает содержимое: RMD по RFC 959 законен
// только для пустого каталога, а рекурсивное удаление одной строкой пути из
// команды клиента недопустимо.
func (f *filesystem) Rmdir(ctx context.Context, path string) error {
	fullPath, err := f.resolve(path)
	if err != nil {
		return err
	}

	return os.Remove(fullPath)
}
