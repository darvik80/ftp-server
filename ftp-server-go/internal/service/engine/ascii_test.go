package engine

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// withLocalEOL подменяет локальный конец строки. На Windows он совпадает с
// сетевым, и проверка конвертации на этой машине стала бы неразличима: тесты
// ставят LF и прогоняют оба направления независимо от платформы.
func withLocalEOL(t *testing.T, eol []byte) {
	t.Helper()

	prev := localEOL
	localEOL = eol
	t.Cleanup(func() { localEOL = prev })
}

// readChunked читает маленькими порциями: состояние eolReader (отложенный CR и
// сконвертированный кусок) проявляется только когда вызов Read не длиннее
// конвертированных байтов.
func readChunked(t *testing.T, r io.Reader, size int) string {
	t.Helper()

	b := &bytes.Buffer{}
	p := make([]byte, size)
	for {
		n, err := r.Read(p)
		b.Write(p[:n])
		if err != nil {
			if errors.Is(err, io.EOF) {
				return b.String()
			}
			t.Fatalf("чтение после %q: %v", b.String(), err)
		}
	}
}

func TestEOLReader(t *testing.T) {
	withLocalEOL(t, []byte("\n"))

	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"plain text", "plain text"},
		{"one\ntwo", "one\r\ntwo"},
		{"one\r\ntwo", "one\r\ntwo"},
		// Одиночный CR — тоже конец строки: файл, скачанный с другой системы,
		// иначе получил бы удвоенные переводы.
		{"one\rtwo", "one\r\ntwo"},
		// Два CR подряд не сливаются в один перевод.
		{"a\r\rb", "a\r\n\r\nb"},
		{"a\r\r\nb", "a\r\n\r\nb"},
		{"trailing\n", "trailing\r\n"},
		// Обрывок в конце файла — конец последней строки, а не мусор.
		{"dangling\r", "dangling\r\n"},
		{"\n\n", "\r\n\r\n"},
		{"a\nb\nc\r\n", "a\r\nb\r\nc\r\n"},
	}

	for _, tt := range tests {
		for _, size := range []int{1, 2, 3, 4096} {
			r := &eolReader{src: bufio.NewReader(strings.NewReader(tt.in))}
			if got := readChunked(t, r, size); got != tt.want {
				t.Errorf("Read(%q) buf=%d: %q, want %q", tt.in, size, got, tt.want)
			}
		}
	}
}

// TestEOLReaderIdempotent: отдача уже скачанного в ASCII файла не должна менять
// его второй раз — конвертация обязана быть устойчивой к повтору.
func TestEOLReaderIdempotent(t *testing.T) {
	withLocalEOL(t, []byte("\n"))

	src := "раз\nдва\r\nтри\n"
	once := &eolReader{src: bufio.NewReader(strings.NewReader(src))}
	network := readChunked(t, once, 7)
	twice := &eolReader{src: bufio.NewReader(strings.NewReader(network))}
	if got := readChunked(t, twice, 5); got != network {
		t.Errorf("повторная отдача меняет данные: %q после %q", got, network)
	}
}

func TestEOLWriter(t *testing.T) {
	withLocalEOL(t, []byte("\n"))

	tests := []struct {
		name   string
		chunks []string
		want   string
	}{
		{"пусто", nil, ""},
		{"без переводов", []string{"text"}, "text"},
		{"CRLF", []string{"a\r\nb\r\n"}, "a\nb\n"},
		{"LF", []string{"a\nb"}, "a\nb"},
		// Граница между Write делит CRLF пополам — перевод не должен удвоиться
		// и не должен потеряться.
		{"CRLF по кускам", []string{"a\r", "\nb"}, "a\nb"},
		{"CR в конце куска", []string{"a\r", "b"}, "a\nb"},
		{"два CR", []string{"a\r\rb"}, "a\n\nb"},
		{"два CR по кускам", []string{"a\r", "\r", "b"}, "a\n\nb"},
		{"висячий CR", []string{"a\r"}, "a\n"},
		{"несколько переводов", []string{"a\r\n\r\nb"}, "a\n\nb"},
		{"длинный ввод", []string{"multi\r\nline\r\ntext\n"}, "multi\nline\ntext\n"},
	}

	for _, tt := range tests {
		buf := &bytes.Buffer{}
		w := &eolWriter{dst: buf}
		for _, c := range tt.chunks {
			// Полное число байтов при nil-ошибке требует контракт io.Writer:
			// отложенный CR не имеет права уменьшать возврат.
			n, err := w.Write([]byte(c))
			if err != nil {
				t.Fatalf("%s: Write(%q): %v", tt.name, c, err)
			}
			if n != len(c) {
				t.Errorf("%s: Write(%q) = %d, want %d", tt.name, c, n, len(c))
			}
		}
		if err := w.Close(); err != nil {
			t.Fatalf("%s: Close: %v", tt.name, err)
		}
		if got := buf.String(); got != tt.want {
			t.Errorf("%s: в файле %q, want %q", tt.name, got, tt.want)
		}
	}
}

// errWriter пропускает первые allow записей, дальше отказывает: так проверяется
// и обычный путь ошибки, и путь с отложенным CR, где первая байта обязана уйти.
type errWriter struct {
	allow int
	err   error
}

func (w *errWriter) Write(p []byte) (int, error) {
	if w.allow > 0 {
		w.allow--

		return len(p), nil
	}

	return 0, w.err
}

func TestEOLWriterError(t *testing.T) {
	withLocalEOL(t, []byte("\n"))

	w := &eolWriter{dst: &errWriter{err: errors.New("disk full")}}
	if _, err := w.Write([]byte("данные")); err == nil {
		t.Error("ошибка приёмника не дошла до вызывающего")
	}
	// Отложенный CR в Close тоже обязан сообщить об отказе.
	pending := &eolWriter{dst: &errWriter{allow: 1, err: errors.New("disk full")}}
	if _, err := pending.Write([]byte("x\r")); err != nil {
		t.Fatalf("Write с отложенным CR: %v", err)
	}
	if err := pending.Close(); err == nil {
		t.Error("Close потерял ошибку записи конца строки")
	}
}

func TestSourceDestPassthroughForImage(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	wantCode(t, "TYPE I", e.Exec(t.Context(), s, "TYPE I"), FTPCodeCommandCompleted)

	src := &closeReader{r: strings.NewReader("a\nb")}
	if got := e.source(s, src); got != io.ReadCloser(src) {
		t.Error("в IMAGE источник обёрнут: конвертация портит байты")
	}
	dst := &closeWriter{}
	if got := e.dest(s, dst); got != io.WriteCloser(dst) {
		t.Error("в IMAGE приёмник обёрнут")
	}
}

// TestAsciiWrappersCloseFile: обёртка держит дескриптор, и её Close обязан
// закрыть файл — иначе передача оставляет открытые дескрипторы на каждом RETR.
func TestAsciiWrappersCloseFile(t *testing.T) {
	withLocalEOL(t, []byte("\n"))
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)

	src := &closeReader{r: strings.NewReader("a\nb")}
	wrapped := e.source(s, src)
	if got := readChunked(t, wrapped, 4096); got != "a\r\nb" {
		t.Errorf("источник = %q", got)
	}
	if err := wrapped.Close(); err != nil {
		t.Fatalf("Close источника: %v", err)
	}
	if !src.closed {
		t.Error("файл не закрыт вместе с источником")
	}

	buf := &bytes.Buffer{}
	file := &closeWriter{w: buf}
	dest := e.dest(s, file)
	if _, err := io.WriteString(dest, "a\r\nb\r"); err != nil {
		t.Fatalf("запись в приёмник: %v", err)
	}
	if err := dest.Close(); err != nil {
		t.Fatalf("Close приёмника: %v", err)
	}
	if buf.String() != "a\nb\n" {
		t.Errorf("в файле %q, want переводы и флеш отложенного CR", buf.String())
	}
	if !file.closed {
		t.Error("файл не закрыт вместе с приёмником")
	}
}
