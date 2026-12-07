package engine

import (
	"context"
	"fmt"
	"ftp-server-go/internal/service/engine/filesystem"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	lsRecent   = "Jan _2 15:04"
	lsOld      = "Jan _2 2006"
	lsBoundary = 183 * 24 * time.Hour
)

func formatList(entries []filesystem.DirEntry) io.ReadCloser {
	return io.NopCloser(&listReader{entries: entries})
}

// listReader отдаёт по одной отрисованной строке, чтобы листинг каталога
// не материализовался в памяти соединения.
type listReader struct {
	entries []filesystem.DirEntry
	next    string
	i       int
}

func (r *listReader) Read(p []byte) (int, error) {
	for r.next == "" {
		if r.i >= len(r.entries) {
			return 0, io.EOF
		}
		r.next = renderLS(r.entries[r.i])
		r.i++
	}
	n := copy(p, r.next)
	r.next = r.next[n:]
	return n, nil
}

func renderLS(e filesystem.DirEntry) string {
	var b strings.Builder
	b.WriteString(lsMode(e))
	b.WriteString(" 1 ftp ftp ")
	b.WriteString(strconv.FormatInt(lsSize(e), 10))
	b.WriteByte(' ')
	b.WriteString(lsTime(e.ModTime, time.Now()))
	b.WriteByte(' ')
	b.WriteString(lsName(e.Name))
	if e.IsLink && e.Target != "" {
		b.WriteString(" -> ")
		b.WriteString(lsName(e.Target))
	}
	b.WriteString("\r\n")
	return b.String()
}

func lsMode(e filesystem.DirEntry) string {
	t := byte('-')
	switch {
	case e.IsDir:
		t = 'd'
	case e.IsLink:
		t = 'l'
	}
	m := e.Mode.Perm()
	if m == 0 {
		if e.IsDir {
			m = 0o755
		} else {
			m = 0o644
		}
	}
	out := []byte{t, '-', '-', '-', '-', '-', '-', '-', '-', '-'}
	const bits = "rwxrwxrwx"
	for i := range 9 {
		if m&(1<<uint(8-i)) != 0 {
			out[1+i] = bits[i]
		}
	}
	return string(out)
}

func lsSize(e filesystem.DirEntry) int64 {
	if e.IsDir {
		return 0
	}
	return e.Size
}

func lsTime(mtime, now time.Time) string {
	if mtime.IsZero() {
		return now.Format(lsRecent)
	}
	if d := now.Sub(mtime); d > lsBoundary || d < -lsBoundary {
		return mtime.Format(lsOld)
	}
	return mtime.Format(lsRecent)
}

// lsName заменяет управляющие символы: в LIST нет механизма экранирования,
// а одна такая строка ломает разбор листинга у клиента.
func lsName(name string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, name)
}

func (e *defEngine) handleLIST(ctx context.Context, s *Session, args []string) Decision {
	target := s.Dir
	if len(args) > 0 {
		target = s.resolve(args[0])
	}

	d, err := e.fs.ReadDir(ctx, s.realPath(target))
	if err != nil {
		return Decision{
			Reply: ReplyByCode(FTPCodeFileUnavailable),
		}
	}

	return Decision{
		// 150 «файл в порядке, сейчас откроем канал»: 225 зарезервирован под
		// ответ на PBSZ/просто состояние канала, а передача ещё не началась.
		Reply: ReplyByCode(FTPCodeFileStatusOk),
		Transfer: &Transfer{
			Kind:   TransferList,
			Path:   target,
			Source: formatList(d),
		},
	}
}

// handleCWD меняет текущий каталог. Ответ 250, а не 200: таблица RFC 959 §4.2.2
// относит удачную смену каталога к «requested file action okay, completed».
func (e *defEngine) handleCWD(ctx context.Context, s *Session, args []string) Decision {
	if len(args) == 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	return e.chdir(ctx, s, args[0])
}

// handleCDUP — частный случай CWD с «..» (§4.1.2), коды общие с CWD. Таблица
// §4.2.2 даёт CDUP 200, но текст команды требует идентичности с CWD, то есть 250.
func (e *defEngine) handleCDUP(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	return e.chdir(ctx, s, "..")
}

// chdir — общее тело CWD и CDUP, чтобы проверки не разъехались на две копии.
func (e *defEngine) chdir(ctx context.Context, s *Session, arg string) Decision {
	target := s.resolve(arg)
	info, err := e.fs.Stat(ctx, s.realPath(target))
	if err != nil {
		return Decision{
			Reply: ReplyByCode(FTPCodeFileUnavailable),
		}
	}
	if !info.IsDir {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+" is not a directory"),
		}
	}

	s.Dir = target

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileActionCompleted, "\""+target+"\" is the current directory"),
	}
}

func (e *defEngine) handlePWD(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}
	// §4.2.2 и приложение к §5: 257 отдаётся как `257 "<dir>" <commentary>`,
	// кавычка внутри имени удваивается. Без ограничительных кавычек клиент,
	// ищущий конец поля, берёт всю строку и получает путь с хвостом текста.
	dir := strings.ReplaceAll(s.Dir, "\"", "\"\"")

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeDirectoryCreated, fmt.Sprintf("\"%s\" is current directory", dir)),
	}
}
