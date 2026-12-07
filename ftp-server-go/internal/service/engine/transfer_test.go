package engine

import (
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"ftp-server-go/internal/service/engine/filesystem"
)

// loopback возвращает адрес свободной эфемерной точки: на Windows bind на
// «127.0.0.1:0» — единственный способ не угадать с занятым портом.
func loopback(t *testing.T) (net.IP, int) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("нет loopback: %v", err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()

	return net.IPv4(127, 0, 0, 1), addr.Port
}

// acceptLater начинает принимать до RunTransfer: сервер подключается сам, и
// соединение должно стоять в очереди уже к моменту dial. Возвращает канал с
// conn'ом (nil — если принять не удалось).
func acceptLater(t *testing.T, ln net.Listener) <-chan net.Conn {
	t.Helper()

	ch := make(chan net.Conn, 1)
	go func() {
		tc, ok := ln.(*net.TCPListener)
		if !ok {
			t.Errorf("unexpected listener type %T", ln)
			ch <- nil
			return
		}
		if err := tc.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Errorf("accept deadline: %v", err)
			ch <- nil
			return
		}
		c, err := ln.Accept()
		if err != nil {
			t.Errorf("accept: %v", err)
			ch <- nil
			return
		}
		ch <- c
	}()

	return ch
}

func mustAccept(t *testing.T, ch <-chan net.Conn) net.Conn {
	t.Helper()

	c, ok := <-ch
	if !ok || c == nil {
		t.Fatal("клиентское соединение по каналу данных не принято")
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func readWithDeadline(t *testing.T, c net.Conn) string {
	t.Helper()

	tc, ok := c.(*net.TCPConn)
	if !ok {
		t.Fatalf("unexpected conn type %T", c)
	}
	if err := tc.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("read deadline: %v", err)
	}
	b, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("чтение канала данных: %v", err)
	}
	return string(b)
}

// TestRunTransferActive — активный режим: сервер сам подключается к клиенту,
// пишет данные и закрывает канал до финального ответа.
func TestRunTransferActive(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("нет loopback: %v", err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.IPv4(127, 0, 0, 1), Port: addr.Port}
	src := &closeReader{r: strings.NewReader("строка листинга\r\n")}
	incoming := acceptLater(t, ln)

	res := e.RunTransfer(t.Context(), s, &Transfer{Kind: TransferList, Path: "/x", Source: src})
	if res.Status != TransferDone {
		t.Fatalf("Status = %d (%v), want TransferDone", res.Status, res.Err)
	}

	c := mustAccept(t, incoming)
	if got := readWithDeadline(t, c); got != "строка листинга\r\n" {
		t.Errorf("по каналу ушло %q", got)
	}
	if !src.closed {
		t.Error("источник передачи не закрыт: дескриптор файла переживёт команду")
	}
	// Канал одноразовый: следующая передача требует нового PORT/PASV.
	if s.Data != nil {
		t.Errorf("Data = %+v после передачи, want nil", s.Data)
	}
}

// TestRunTransferPassive — пассивный режим: принимаем на сокет, поднятый PASV.
func TestRunTransferPassive(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)

	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.Data.Port)), 2*time.Second)
	if err != nil {
		t.Fatalf("клиент не подключился к 227: %v", err)
	}
	defer c.Close()

	res := e.RunTransfer(ctx, s, &Transfer{Kind: TransferList, Path: "/x", Source: &closeReader{r: strings.NewReader("пассив\r\n")}})
	if res.Status != TransferDone {
		t.Fatalf("Status = %d (%v), want TransferDone", res.Status, res.Err)
	}
	if got := readWithDeadline(t, c); got != "пассив\r\n" {
		t.Errorf("по каналу ушло %q", got)
	}
	if s.listener != nil {
		t.Error("пассивный сокет пережил передачу")
	}
}

func TestRunTransferFailures(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	t.Run("нет источника", func(t *testing.T) {
		res := e.RunTransfer(ctx, s, &Transfer{Kind: TransferList, Path: "/x"})
		if res.Status != TransferLocalError {
			t.Errorf("Status = %d, want TransferLocalError", res.Status)
		}
		if res.Err == nil {
			t.Error("ошибка не записана: в журнале будет пусто")
		}
	})

	t.Run("клиент не слушает", func(t *testing.T) {
		ip, port := loopback(t)
		s.Data = &DataEndpoint{Mode: DataActive, Ip: ip, Port: port}
		res := e.RunTransfer(ctx, s, &Transfer{Kind: TransferList, Path: "/x", Source: &closeReader{r: strings.NewReader("x")}})
		if res.Status != TransferConnFailed {
			t.Errorf("Status = %d (%v), want TransferConnFailed", res.Status, res.Err)
		}
		wantCode(t, "итог неудачной передачи", Decision{Reply: e.CompleteTransfer(ctx, s, res)}, FTPCodeDataConnectionUnavailable)
	})

	t.Run("пассивный сокет потерян", func(t *testing.T) {
		s.Data = &DataEndpoint{Mode: DataPassive, Ip: net.IPv4(127, 0, 0, 1), Port: 1}
		s.listener = nil
		res := e.RunTransfer(ctx, s, &Transfer{Kind: TransferList, Path: "/x", Source: &closeReader{r: strings.NewReader("x")}})
		if res.Status != TransferConnFailed {
			t.Errorf("Status = %d (%v), want TransferConnFailed", res.Status, res.Err)
		}
	})

	t.Run("режим не задан", func(t *testing.T) {
		s.Data = &DataEndpoint{Mode: DataNone, Ip: net.IPv4(127, 0, 0, 1), Port: 1}
		res := e.RunTransfer(ctx, s, &Transfer{Kind: TransferList, Path: "/x", Source: &closeReader{r: strings.NewReader("x")}})
		if res.Status != TransferConnFailed {
			t.Errorf("Status = %d (%v), want TransferConnFailed", res.Status, res.Err)
		}
	})
}

// TestListPipeline — весь путь команды передачи: LIST даёт 150 и Transfer,
// данные уходят по каналу данных, итог — 226 после закрытия канала (§4.1.2).
func TestListPipeline(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	now := time.Now()
	fsys.dirs["/список"] = []filesystem.DirEntry{
		{Name: "sub dir", IsDir: true, Mode: 0o755, ModTime: now},
		{Name: "a.txt", Size: 5, Mode: 0o644, ModTime: now},
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("нет loopback: %v", err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.IPv4(127, 0, 0, 1), Port: addr.Port}
	incoming := acceptLater(t, ln)

	// Первый ответ обязан уйти до закрытия канала.
	d := e.Exec(ctx, s, "LIST /список")
	wantCode(t, "LIST /список", d, FTPCodeFileStatusOk)
	if d.Transfer == nil {
		t.Fatal("LIST без Transfer")
	}
	if d.Transfer.Path != "/список" {
		t.Errorf("Path = %q, want /список", d.Transfer.Path)
	}

	res := e.RunTransfer(ctx, s, d.Transfer)
	if res.Status != TransferDone {
		t.Fatalf("Status = %d (%v), want TransferDone", res.Status, res.Err)
	}
	if res.Kind != TransferList {
		t.Errorf("Kind = %d, want TransferList", res.Kind)
	}

	body := readWithDeadline(t, mustAccept(t, incoming))
	// Порядок строк — порядок чтения каталога: «sub dir» идёт первым, поэтому
	// проверяется окончание каждой строки, а не конца тела.
	lines := strings.Split(strings.TrimSuffix(body, "\r\n"), "\r\n")
	if len(lines) != 2 {
		t.Fatalf("листинг = %q: want 2 строки", body)
	}
	if !strings.HasSuffix(lines[0], "sub dir") || !strings.HasSuffix(lines[1], "a.txt") {
		t.Errorf("листинг по каналу = %q", body)
	}
	if !strings.Contains(lines[1], " 5 ") {
		t.Errorf("размер файла не попал в листинг: %q", lines[1])
	}
	if strings.Count(body, "\r\n") != 2 {
		t.Errorf("листинг = %q: две записи должны дать ровно два CRLF", body)
	}

	final := e.CompleteTransfer(ctx, s, res)
	if final.Code != FTPCodeDataConnectionClosed {
		t.Errorf("итог = %d, want 226", final.Code)
	}
}
