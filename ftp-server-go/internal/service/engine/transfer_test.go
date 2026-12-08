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
		wantCodes(t, "итог неудачной передачи", e.CompleteTransfer(ctx, s, res), FTPCodeDataConnectionUnavailable)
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
	wantCodes(t, "итог LIST", final, FTPCodeDataConnectionClosed)
}

// TestExecWaitsForActiveTransfer — между началом передачи и её итогом другие
// команды не исполняются: §4.1.2 ставит 226/426 раньше следующего ответа, поэтому
// поток команд ждёт освобождения слота. ABOR этим ожиданием не связан — иначе он
// пришёл бы уже после конца копии.
func TestExecWaitsForActiveTransfer(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	fsys.mkFile("/a.txt", "x")
	withActiveData(s)

	d := e.Exec(ctx, s, "RETR /a.txt")
	wantCode(t, "RETR /a.txt", d, FTPCodeFileStatusOk)

	next := make(chan Decision, 1)
	go func() { next <- e.Exec(ctx, s, "NOOP") }()
	select {
	case dd := <-next:
		t.Fatalf("NOOP исполнился до конца передачи: код %d", dd.Reply.Code)
	case <-time.After(100 * time.Millisecond):
	}

	d.Transfer.End()
	select {
	case dd := <-next:
		wantCode(t, "NOOP после End", dd, FTPCodeCommandCompleted)
	case <-time.After(2 * time.Second):
		t.Fatal("End не снял ожидание со следующей команды")
	}
}

// TestRunTransferBothDirections гоняет канал по-настоящему: исходящее направление
// (RETR) и входящее (STOR) одним и тем же кодом RunTransfer.
func TestRunTransferBothDirections(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")
	wantCode(t, "TYPE I", e.Exec(ctx, s, "TYPE I"), FTPCodeCommandCompleted)

	// Исходящая: клиент подключается к порту из 227 и читает до закрытия.
	fsys.mkFile("/out.bin", "payload")
	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	d := e.Exec(ctx, s, "RETR /out.bin")
	wantCode(t, "RETR /out.bin", d, FTPCodeFileStatusOk)

	client, err := net.Dial("tcp", net.JoinHostPort(s.Data.Ip.String(), strconv.Itoa(s.Data.Port)))
	if err != nil {
		t.Fatalf("dial пассивного канала: %v", err)
	}
	defer client.Close()

	res := e.RunTransfer(ctx, s, d.Transfer)
	if res.Status != TransferDone || res.Err != nil {
		t.Fatalf("RETR: %+v", res)
	}
	// Итог отдан — слот освобождается, как это делает транспорт после записи 226.
	d.Transfer.End()
	buf := make([]byte, 32)
	n, err := client.Read(buf)
	if err != nil || string(buf[:n]) != "payload" {
		t.Fatalf("по каналу пришло %q, %v", buf[:n], err)
	}
	// Канал закрыт сервером — финальный ответ 226 по §4.2.2 идёт после этого.
	if _, err := client.Read(buf); err == nil {
		t.Error("канал данных не закрыт после передачи")
	}

	// Входящая: то же состояние, но копируется в файл, а не из него.
	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	d = e.Exec(ctx, s, "STOR /in.bin")
	wantCode(t, "STOR /in.bin", d, FTPCodeFileStatusOk)

	client2, err := net.Dial("tcp", net.JoinHostPort(s.Data.Ip.String(), strconv.Itoa(s.Data.Port)))
	if err != nil {
		t.Fatalf("dial пассивного канала для STOR: %v", err)
	}
	defer client2.Close()
	if _, err := client2.Write([]byte("привет\n")); err != nil {
		t.Fatalf("запись в канал: %v", err)
	}
	// Без закрытия io.Copy ждал бы EOF до дедлайна канала.
	_ = client2.Close()

	res = e.RunTransfer(ctx, s, d.Transfer)
	if res.Status != TransferDone || res.Err != nil {
		t.Fatalf("STOR: %+v", res)
	}
	d.Transfer.End()
	if got := fsys.content("/in.bin"); got != "привет\n" {
		t.Errorf("принято %q, want привет\\n", got)
	}

	// PORT/PASV одноразовы: следующая передача обязана потребовать новый канал.
	wantCode(t, "RETR без нового канала", e.Exec(ctx, s, "RETR /out.bin"), FTPCodeIncorrectSequenceOfCommands)
}

// TestRunTransferNoSource: передача без источника и без приёмника — ошибка
// программы, а не клиента; она обязана ответить 451, а не упасть.
func TestRunTransferNoSource(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	withActiveData(s)

	res := e.RunTransfer(t.Context(), s, &Transfer{Kind: TransferRetr, Path: "/x"})
	if res.Status != TransferLocalError {
		t.Errorf("status = %d, want TransferLocalError", res.Status)
	}
	wantCodes(t, "итог передачи без источника",
		e.CompleteTransfer(t.Context(), s, res), FTPCodeFileUnavailableLocal)
}

// TestTransferDiscard закрывает файлы, когда транспорт не сумел отдать 150:
// иначе открытый под STOR дескриптор останется висеть до конца сессии.
func TestTransferDiscard(t *testing.T) {
	src := &closeReader{r: strings.NewReader("x")}
	dst := &closeWriter{}

	(&Transfer{Source: src, Destination: dst}).Discard()

	if !src.closed || !dst.closed {
		t.Errorf("Discard: source=%v destination=%v, want оба закрыты", src.closed, dst.closed)
	}
	(&Transfer{}).Discard()
}

// TestExecTransferRequiresDataEndpoint — 503 «bad sequence»: PORT/PASV нет, и
// передача не начата, но вторую строку ответа транспорт всё равно ждёт бы.
func TestExecTransferRequiresDataEndpoint(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	fsys.dirs["/x"] = []filesystem.DirEntry{{Name: "a", Size: 1, Mode: 0o644, ModTime: time.Now()}}

	d := e.Exec(ctx, s, "LIST /x")
	wantCode(t, "LIST /x без PORT/PASV", d, FTPCodeIncorrectSequenceOfCommands)
	if d.Transfer != nil {
		t.Error("Transfer остался в решении: транспорт полез бы в закрытый канал")
	}
	if d.Close {
		t.Error("ошибка последовательности не должна закрывать соединение")
	}

	// Тот же путь с PORT проходит: проверка только про наличие канала.
	s.Data = &DataEndpoint{Mode: DataActive, Ip: net.ParseIP("127.0.0.1"), Port: 1}
	d = e.Exec(ctx, s, "LIST /x")
	wantCode(t, "LIST /x с PORT", d, FTPCodeFileStatusOk)
	if d.Transfer != nil {
		_ = d.Transfer.Source.Close()
	}
}

func TestTransferCloseFiles(t *testing.T) {
	src := &closeReader{r: strings.NewReader("x")}
	dst := &closeWriter{}

	(&Transfer{Source: src, Destination: dst}).closeFiles()

	if !src.closed || !dst.closed {
		t.Errorf("closeFiles: source=%v destination=%v, want оба закрыты", src.closed, dst.closed)
	}

	// Частичная передача (только чтение) не должна паниковать на nil.
	(&Transfer{Source: &closeReader{r: strings.NewReader("y")}}).closeFiles()
	(&Transfer{}).closeFiles()
}

func TestCompleteTransferCodes(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	tests := []struct {
		status TransferStatus
		want   []FtpCode
	}{
		{TransferDone, []FtpCode{FTPCodeDataConnectionClosed}},
		{TransferConnFailed, []FtpCode{FTPCodeDataConnectionUnavailable}},
		// Обрыв без ABOR — одно 426: клиенту нечего подтверждать.
		{TransferAborted, []FtpCode{FTPCodeConnectionClosed}},
		{TransferLocalError, []FtpCode{FTPCodeFileUnavailableLocal}},
	}

	for _, tt := range tests {
		rs := e.CompleteTransfer(ctx, s, TransferResult{Status: tt.status})
		if len(rs) != len(tt.want) {
			t.Fatalf("CompleteTransfer(%d) = %d ответа, want %d", tt.status, len(rs), len(tt.want))
		}
		for i, r := range rs {
			if r.Code != tt.want[i] {
				t.Errorf("CompleteTransfer(%d)[%d] code = %d, want %d", tt.status, i, r.Code, tt.want[i])
			}
		}
	}
}
