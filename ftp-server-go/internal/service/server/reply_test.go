package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"ftp-server-go/internal/service/engine"
)

type errWriter struct{ err error }

func (w *errWriter) Write(p []byte) (int, error) { return 0, w.err }

func newReplyTester() *server {
	return &server{logC: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// TestReplySingleLine — регресс на лишнее <CRLF> хвостом: каждая строка ответа
// уже закрыта CRLF, а терминатор «<code> End» нужен только многострочному
// ответу. Пустую строку клиент читает как начало следующего ответа.
func TestReplySingleLine(t *testing.T) {
	s := newReplyTester()

	var b strings.Builder
	if err := s.reply(&b, engine.ReplyByCode(engine.FTPCodeDataConnectionClosed)); err != nil {
		t.Fatalf("reply: %v", err)
	}

	want := "226 Closing data connection.\r\n"
	if b.String() != want {
		t.Errorf("reply = %q, want %q", b.String(), want)
	}
	if strings.HasSuffix(b.String(), "\r\n\r\n") {
		t.Error("хвостовой CRLF вернулся: ответ оканчивается пустой строкой")
	}
}

func TestReplySingleLineCustomMessage(t *testing.T) {
	s := newReplyTester()

	var b strings.Builder
	if err := s.reply(&b, engine.ReplyByCodeAndMsg(engine.FTPCodeSystemType, "UNIX Type: L8")); err != nil {
		t.Fatalf("reply: %v", err)
	}
	if b.String() != "215 UNIX Type: L8\r\n" {
		t.Errorf("reply = %q", b.String())
	}
}

// TestReplyMultilineWithBody — форма FEAT: код с дефисом на строке сообщения,
// ровно один ведущий пробел на строке данных, терминатор без дефиса (RFC 959
// §4.2, RFC 2389 §3.2).
func TestReplyMultilineWithBody(t *testing.T) {
	s := newReplyTester()

	r := engine.ReplyByCodeAndMsgAndBody(engine.FTPCodeSystemStatus, "Extensions supported", []string{"UTF8"})

	var b strings.Builder
	if err := s.reply(&b, r); err != nil {
		t.Fatalf("reply: %v", err)
	}
	want := "211-Extensions supported\r\n UTF8\r\n211 End\r\n"
	if b.String() != want {
		t.Errorf("reply = %q, want %q", b.String(), want)
	}
}

// TestReplyBodyWithoutFirstLine — регресс на прежний сборщик: тело есть, а
// строки сообщения нет, и без дефолтного текста первой строки не было вовсе.
func TestReplyBodyWithoutFirstLine(t *testing.T) {
	s := newReplyTester()

	var b strings.Builder
	if err := s.reply(&b, engine.Reply{Code: engine.FTPCodeSystemStatus, Body: []string{"x"}}); err != nil {
		t.Fatalf("reply: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(b.String(), "\r\n"), "\r\n")
	if len(lines) != 3 {
		t.Fatalf("reply = %q, want 3 строки", b.String())
	}
	if !strings.HasPrefix(lines[0], "211-") {
		t.Errorf("первая строка %q, want начинаться с «211-»", lines[0])
	}
	if lines[1] != " x" {
		t.Errorf("строка данных %q, want « x» (один ведущий пробел)", lines[1])
	}
	if lines[2] != "211 End" {
		t.Errorf("терминатор %q, want «211 End»", lines[2])
	}
}

func TestReplyMultipleMessageLines(t *testing.T) {
	s := newReplyTester()

	r := engine.Reply{Code: engine.FTPCodeHelpMessage, Messages: []string{"The following commands are recognized:", "USER", "PASS"}}

	var b strings.Builder
	if err := s.reply(&b, r); err != nil {
		t.Fatalf("reply: %v", err)
	}
	want := "214-The following commands are recognized:\r\n214-USER\r\n214-PASS\r\n214 End\r\n"
	if b.String() != want {
		t.Errorf("reply = %q, want %q", b.String(), want)
	}
}

// TestReplyTerminatorHasNoSpaceBeforeEnd — по §4.2 терминатор это
// «<code><SP><text><CRLF>»; «214End» клиент не разберёт.
func TestReplyTerminatorForm(t *testing.T) {
	s := newReplyTester()

	var b strings.Builder
	if err := s.reply(&b, engine.Reply{Code: engine.FTPCodeCommandCompleted, Messages: []string{"a", "b"}}); err != nil {
		t.Fatalf("reply: %v", err)
	}
	if !strings.HasSuffix(b.String(), "200 End\r\n") {
		t.Errorf("терминатор = %q", b.String())
	}
}

func TestReplyLineEndings(t *testing.T) {
	s := newReplyTester()

	replies := []engine.Reply{
		engine.ReplyByCode(engine.FTPCodeCommandCompleted),
		engine.ReplyByCodeAndMsgAndBody(engine.FTPCodeSystemStatus, "Extensions supported", []string{"UTF8", "MLST"}),
		{Code: engine.FTPCodeHelpMessage, Messages: []string{"one", "two"}, Body: []string{" ", "  два пробела"}},
	}

	for _, r := range replies {
		var b strings.Builder
		if err := s.reply(&b, r); err != nil {
			t.Fatalf("reply: %v", err)
		}
		out := b.String()
		// Голый LF в управляющем потоке NVT ASCII — ошибка разбора у клиента.
		if strings.Count(out, "\n") != strings.Count(out, "\r\n") {
			t.Errorf("в ответе есть перевод строки без CR: %q", out)
		}
		if !strings.HasSuffix(out, "\r\n") {
			t.Errorf("ответ не кончается CRLF: %q", out)
		}
		for _, line := range strings.Split(strings.TrimSuffix(out, "\r\n"), "\r\n") {
			if line == "" {
				t.Errorf("пустая строка внутри ответа: %q", out)
			}
		}
	}
}

func TestReplyPropagatesWriteError(t *testing.T) {
	s := newReplyTester()
	want := errors.New("broken pipe")

	if err := s.reply(&errWriter{err: want}, engine.ReplyByCode(engine.FTPCodeCommandCompleted)); !errors.Is(err, want) {
		t.Errorf("reply err = %v, want %v", err, want)
	}
}

// TestAcquire держит ограничитель сессий: освобождение по ctx.Done обязательно,
// иначе остановка процесса зависнет на ждать свободных слотов.
func TestAcquire(t *testing.T) {
	guard := make(chan struct{}, 1)

	if !acquire(t.Context(), guard) {
		t.Fatal("первый слот не взят")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if acquire(ctx, guard) {
		t.Error("второй слот взят при заполненном ограничителе")
	}

	<-guard
	if !acquire(t.Context(), guard) {
		t.Error("слот не освободился")
	}
}
