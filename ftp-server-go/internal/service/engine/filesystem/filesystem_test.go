package filesystem

import (
	"context"
	"errors"
	"ftp-server-go/internal/config"
	"os"
	"path/filepath"
	"testing"
)

func newAt(t *testing.T, root string) Filesystem {
	t.Helper()

	f, err := New(&config.Config{Filesystem: config.FilesystemConfig{Root: root}})
	if err != nil {
		t.Fatalf("filesystem.New(%q): %v", root, err)
	}

	return f
}

// TestNewCreatesMissingRoot: корень из конфигурации может указывать на ещё не
// существующий каталог — сервер обязан поднять его сам, иначе первая команда
// отвечает 550 без подсказки о незаполненном `filesystem.root`.
func TestNewCreatesMissingRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "files", "public")
	f := newAt(t, root)

	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("корень не создан: %v", err)
	}
	if !info.IsDir() {
		t.Fatal("корень создан как файл")
	}

	if _, err := f.Stat(t.Context(), "/"); err != nil {
		t.Errorf("Stat(/) = %v, want nil", err)
	}
}

// TestResolveRefusesEscape — граница chroot по RFC 2577 обязана быть здесь, а не
// в вызывающем коде: эти же пути придут из ещё не написанных RETR/STOR/RNTO.
func TestResolveRefusesEscape(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("sekret"), 0o644); err != nil {
		t.Fatal(err)
	}

	f := newAt(t, root)
	ctx := t.Context()

	escaped := []string{
		"../outside.txt",
		"/../outside.txt",
		"sub/../../outside.txt",
		"..",
		"/..",
		string(filepath.Separator) + ".." + string(filepath.Separator) + "outside.txt",
	}

	for _, p := range escaped {
		checks := []struct {
			name string
			err  error
		}{
			{"Stat", statErr(ctx, f, p)},
			{"OpenRead", openReadErr(ctx, f, p)},
			{"OpenWrite", openWriteErr(ctx, f, p)},
			{"ReadDir", readDirErr(ctx, f, p)},
			{"Remove", f.Remove(ctx, p)},
			{"Mkdir", f.Mkdir(ctx, p)},
		}
		for _, c := range checks {
			if !errors.Is(c.err, ErrPathOutsideRoot) {
				t.Errorf("%s(%q) = %v, want ErrPathOutsideRoot", c.name, p, c.err)
			}
		}
	}

	// Побег возможен и через вторую точку переименования.
	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.Rename(ctx, "/inside.txt", "../outside.txt"); !errors.Is(err, ErrPathOutsideRoot) {
		t.Errorf("Rename наружу = %v, want ErrPathOutsideRoot", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("файл за корнем пострадал: %v", err)
	}
}

func statErr(ctx context.Context, f Filesystem, p string) error {
	_, err := f.Stat(ctx, p)
	return err
}

func openReadErr(ctx context.Context, f Filesystem, p string) error {
	_, err := f.OpenRead(ctx, p)
	return err
}

func openWriteErr(ctx context.Context, f Filesystem, p string) error {
	_, err := f.OpenWrite(ctx, p, false)
	return err
}

func readDirErr(ctx context.Context, f Filesystem, p string) error {
	_, err := f.ReadDir(ctx, p)
	return err
}

// TestRmdirDoesNotRecurse: RMD по RFC 959 удаляет пустой каталог. Рекурсивное
// удаление превращает одну строку пути от клиента в стирание дерева.
func TestRmdirDoesNotRecurse(t *testing.T) {
	root := t.TempDir()
	f := newAt(t, root)
	ctx := t.Context()

	if err := f.Mkdir(ctx, "/dir"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	w, err := f.OpenWrite(ctx, "/dir/file.txt", false)
	if err != nil {
		t.Fatalf("OpenWrite: %v", err)
	}
	_ = w.Close()

	if err := f.Rmdir(ctx, "/dir"); err == nil {
		t.Fatal("Rmdir непустого каталога удалён без ошибки")
	}
	if _, err := os.Stat(filepath.Join(root, "dir", "file.txt")); err != nil {
		t.Errorf("содержимое каталога потеряно: %v", err)
	}

	if err := f.Remove(ctx, "/dir/file.txt"); err != nil {
		t.Fatalf("Remove файла: %v", err)
	}
	if err := f.Rmdir(ctx, "/dir"); err != nil {
		t.Errorf("Rmdir пустого каталога: %v", err)
	}
}

// TestSymlinkOutsideRoot: сим link внутри корня, указывающий наружу, не должен
// открывать серверу весь диск. Там, где создание symlink требует прав (Windows),
// тест пропускается.
func TestSymlinkOutsideRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	outside := filepath.Join(dir, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret", "key.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink не поддерживается: %v", err)
	}

	f := newAt(t, root)
	if err := statErr(t.Context(), f, "/link"); !errors.Is(err, ErrPathOutsideRoot) {
		t.Errorf("Stat(/link) = %v, want ErrPathOutsideRoot", err)
	}
	if err := readDirErr(t.Context(), f, "/link/secret"); !errors.Is(err, ErrPathOutsideRoot) {
		t.Errorf("ReadDir(/link/secret) = %v, want ErrPathOutsideRoot", err)
	}
}

// TestSharedNamePrefix: «root» и «root_extra» имеют общий префикс строк, но
// «root» не является родителем «root_extra» — иначе побег выглядит как законный
// путь.
func TestSharedNamePrefix(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	// Файл существует: если граница ошибётся на префиксе имён, Stat вернёт
	// успех, а не ошибку.
	if err := os.WriteFile(filepath.Join(dir, "root_extra"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	f := newAt(t, root)
	if err := statErr(t.Context(), f, "../root_extra"); !errors.Is(err, ErrPathOutsideRoot) {
		t.Errorf("путь с общим префиксом имён принят: %v", err)
	}
}
