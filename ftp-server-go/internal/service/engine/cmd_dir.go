package engine

import (
	"context"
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
	return io.NopCloser(&entryReader{entries: entries, render: renderLS})
}

// formatNames — NLST (§4.1.2): по одному имени в строке, без прав и размеров.
// Формат списка имён определён в RFC строго, поэтому управляющие символы
// заменяются так же, как в LIST: имя с CRLF внутри добавило бы в список запись,
// которой нет на диске.
func formatNames(entries []filesystem.DirEntry) io.ReadCloser {
	return io.NopCloser(&entryReader{entries: entries, render: renderName})
}

func renderName(e filesystem.DirEntry) string {
	return lsName(e.Name) + "\r\n"
}

// entryReader отдаёт по одной отрисованной строке, чтобы список каталога не
// материализовался в памяти соединения: каталог может быть огромным, а канал
// данных пишется потоком.
type entryReader struct {
	entries []filesystem.DirEntry
	render  func(filesystem.DirEntry) string
	next    string
	i       int
}

func (r *entryReader) Read(p []byte) (int, error) {
	for r.next == "" {
		if r.i >= len(r.entries) {
			return 0, io.EOF
		}
		r.next = r.render(r.entries[r.i])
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
		Reply: ReplyByCodeAndMsg(FTPCodeFileStatusOk, "Opening "+e.modeName(s)+" mode data connection for file list"),
		Transfer: &Transfer{
			Kind:   TransferList,
			Path:   target,
			Source: formatList(d),
		},
	}
}

// handleNLST — список имён (§4.1.2). От LIST отличается форматом, а не правами:
// у LIST структура не определена и её разбирает клиент, у NLST ровно
// «<имя> CRLF» на запись.
func (e *defEngine) handleNLST(ctx context.Context, s *Session, args []string) Decision {
	target := s.Dir
	if len(args) > 0 {
		target = s.resolve(args[0])
	}

	d, err := e.fs.ReadDir(ctx, s.realPath(target))
	if err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": directory unavailable"),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileStatusOk, "Opening "+e.modeName(s)+" mode data connection for name list"),
		Transfer: &Transfer{
			Kind:   TransferNlst,
			Path:   target,
			Source: formatNames(d),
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
		Reply: ReplyByCodeAndMsg(FTPCodeFileActionCompleted, quotePath(target)+" is the current directory"),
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
	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeDirectoryCreated, quotePath(s.Dir)+" is current directory"),
	}
}

// handleMKD создаёт каталог одним уровнем: MkdirAll позволил бы клиенту одним
// именем прописать всю ветку, а §4.1.2 описывает создание одной директории.
func (e *defEngine) handleMKD(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}
	if !s.CanWrite {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, "permission denied"),
		}
	}

	target := s.resolve(args[0])
	if err := e.fs.Mkdir(ctx, s.realPath(target)); err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": directory not created"),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeDirectoryCreated, quotePath(target)+" created"),
	}
}

// handleRMD удаляет каталог, и только каталог: файл удаляет DELE.
func (e *defEngine) handleRMD(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}
	if !s.CanWrite {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, "permission denied"),
		}
	}

	target := s.resolve(args[0])
	real := s.realPath(target)

	info, err := e.fs.Stat(ctx, real)
	if err != nil || !info.IsDir {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": is not a directory"),
		}
	}

	// Непустой каталог отвергает сама ОС: RMD по §4.1.2 законен только над
	// пустым, и удаление содержимого не должно случиться «по умолчанию».
	if err := e.fs.Rmdir(ctx, real); err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": directory not removed"),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileActionCompleted, target+" removed"),
	}
}
