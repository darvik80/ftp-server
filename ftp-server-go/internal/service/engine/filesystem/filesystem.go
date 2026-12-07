package filesystem

import (
	"context"
	"ftp-server-go/internal/config"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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

type filesystem struct {
	root string
}

func New(cfg *config.Config) Filesystem {
	return &filesystem{
		root: cfg.Filesystem.Root,
	}
}

func (f *filesystem) OpenRead(ctx context.Context, path string) (io.ReadCloser, error) {
	fullPath := filepath.Join(f.root, path)
	file, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}

	return file, nil
}

func (f *filesystem) OpenWrite(ctx context.Context, path string, append bool) (io.WriteCloser, error) {
	fullPath := filepath.Join(f.root, path)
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
	fullPath := filepath.Join(f.root, path)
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
	fullPath := filepath.Join(f.root, path)
	return os.Remove(fullPath)
}

func (f *filesystem) Rename(ctx context.Context, from, to string) error {
	fullPathFrom := filepath.Join(f.root, from)
	fullPathTo := filepath.Join(f.root, to)
	return os.Rename(fullPathFrom, fullPathTo)
}

func (f *filesystem) ReadDir(ctx context.Context, path string) ([]DirEntry, error) {
	fullPath := filepath.Join(f.root, path)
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
	fullPath := filepath.Join(f.root, path)
	return os.Mkdir(fullPath, 0755)
}

func (f *filesystem) Rmdir(ctx context.Context, path string) error {
	fullPath := filepath.Join(f.root, path)
	return os.RemoveAll(fullPath)
}
