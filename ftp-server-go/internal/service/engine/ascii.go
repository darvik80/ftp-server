package engine

import (
	"bufio"
	"errors"
	"io"
	"runtime"
)

// localEOL — перевод строки в локальном представлении файла. RFC 959 §3.2
// требует конвертировать между сетевым концом строки (CRLF) и локальным, но
// локальное не определяет: оно задаётся системой сервера.
//
// Переменная, а не константа, намеренно: на Windows локальный конец строки
// совпадает с сетевым, и проверка конвертации на этой машине была бы
// неразличима. Тесты ставят "\n" и прогоняют оба направления независимо от того,
// на чём они запущены, а пять реализаций сверяются с правилом, а не со своей
// платформой.
var localEOL = []byte("\n")

func init() {
	if runtime.GOOS == "windows" {
		localEOL = []byte("\r\n")
	}
}

// Сетевой конец строки по §3.1 — всегда CRLF.
var networkEOL = []byte("\r\n")

// eolReader переводит локальные концы строк в сетевые. Одиночные CR и LF
// считаются концом строки наравне с CRLF: иначе файл, уже скачанный в ASCII на
// другой системе, получил бы «\r\r\n», а повторная отдача перестала бы быть
// идемпотентной.
type eolReader struct {
	src *bufio.Reader

	pend [3]byte // сконвертированные байты, ещё не отданные вызову Read
	lo   int
	n    int

	cr bool // предыдущий байт — CR: его LF мог прийти уже в следующем чтении
}

func (r *eolReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	w := 0
	for w < len(p) {
		if r.lo < r.n {
			m := copy(p[w:], r.pend[r.lo:r.n])
			r.lo += m
			w += m

			continue
		}
		r.lo, r.n = 0, 0

		b, err := r.src.ReadByte()
		if err != nil {
			// Висячий CR в конце файла — оборванный перевод строки: он и есть
			// конец последней строки, а не мусор, который надо потерять.
			if errors.Is(err, io.EOF) && r.cr {
				r.cr = false
				r.put('\r', '\n')

				continue
			}
			if w > 0 {
				// Часть данных уже готова; EOF придёт в следующий вызов.
				return w, nil
			}

			return 0, err
		}

		switch {
		case b == '\r':
			// CR за CR: предыдущий стоял один, то есть был оборванным переводом
			// строки — он и есть конец предыдущей строки, потерять его нельзя.
			if r.cr {
				r.put('\r', '\n')
			}
			// Ждём следующий байт: за CR может стоять LF.
			r.cr = true
		case b == '\n':
			r.cr = false
			r.put('\r', '\n')
		case r.cr:
			r.cr = false
			r.put('\r', '\n', b)
		default:
			r.put(b)
		}
	}

	return w, nil
}

func (r *eolReader) put(b ...byte) {
	r.n = copy(r.pend[:], b)
	r.lo = 0
}

// eolWriter делает обратное: сетевые концы строк превращаются в локальные.
// Работает поверх любого io.Writer; состояние per-Write, поэтому обрыв посреди
// CRLF не теряет и не удваивает перевод строки.
type eolWriter struct {
	dst io.Writer

	cr bool
}

func (w *eolWriter) Write(p []byte) (int, error) {
	for i := 0; i < len(p); {
		switch p[i] {
		case '\r':
			// CR за CR означает, что предыдущий стоял один: он уже конец
			// строки, и его нельзя слить со вторым.
			if w.cr {
				if err := w.eol(); err != nil {
					return i, err
				}
			}
			w.cr = true
			i++
		case '\n':
			// Одиночный LF и хвост CRLF дают один и тот же перевод строки.
			if err := w.eol(); err != nil {
				return i, err
			}
			w.cr = false
			i++
		default:
			if w.cr {
				if err := w.eol(); err != nil {
					return i, err
				}
				w.cr = false
			}

			j := i
			for j < len(p) && p[j] != '\r' && p[j] != '\n' {
				j++
			}
			if err := w.all(p[i:j]); err != nil {
				return i, err
			}
			i = j
		}
	}

	// Отложенный CR — не потерянные байты: он будет записан следующим Write или
	// в Close. Возвращать len(p)-1 с nil-ошибкой нельзя: io.Writer требует
	// полного числа при отсутствии ошибки, иначе io.Copy оборвал бы передачу на
	// ErrShortWrite из-за куска, кончившегося на CR.
	return len(p), nil
}

// Close дописывает отложенный CR. Вызывается до закрытия файла: байт,
// оставшийся в состоянии, иначе потерялся бы.
func (w *eolWriter) Close() error {
	if !w.cr {
		return nil
	}
	w.cr = false

	return w.eol()
}

func (w *eolWriter) eol() error { return w.all(localEOL) }

func (w *eolWriter) all(b []byte) error {
	for len(b) > 0 {
		n, err := w.dst.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}

	return nil
}

// asciiSource и asciiDest держат файл, а не только конвертор: закрытие
// передачи обязано закрыть дескриптор, даже когда в буфере остались байты.
type asciiSource struct {
	r io.Reader
	c io.Closer
}

func (a *asciiSource) Read(p []byte) (int, error) { return a.r.Read(p) }
func (a *asciiSource) Close() error               { return a.c.Close() }

type asciiDest struct {
	w io.Writer
	c io.Closer

	conv *eolWriter
}

func (a *asciiDest) Write(p []byte) (int, error) { return a.conv.Write(p) }

func (a *asciiDest) Close() error {
	return errors.Join(a.conv.Close(), a.c.Close())
}

// source оборачивает файл для отдачи. В IMAGE-режиме возвращается как есть:
// правка байтов сделала бы бинарную передачу испорченной, и §3.2 отводит
// конвертацию только типу ASCII.
func (e *defEngine) source(s *Session, f io.ReadCloser) io.ReadCloser {
	if s.Repr.Type != 'A' {
		return f
	}

	return &asciiSource{
		r: &eolReader{src: bufio.NewReader(f)},
		c: f,
	}
}

func (e *defEngine) dest(s *Session, f io.WriteCloser) io.WriteCloser {
	if s.Repr.Type != 'A' {
		return f
	}

	return &asciiDest{w: f, c: f, conv: &eolWriter{dst: f}}
}
