package engine

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParsePortArg(t *testing.T) {
	tests := []struct {
		arg      string
		wantIP   string
		wantPort int
		wantErr  bool
	}{
		{"127,0,0,1,39,200", "127.0.0.1", 39*256 + 200, false},
		{"192,168,0,1,8,1", "192.168.0.1", 2049, false},
		{"10,0,0,255,255,255", "10.0.0.255", 65535, false},
		// Пробелы вокруг полей §2.2 не запрещает, а Atoi их терпит.
		{"127 , 0 , 0 , 1 , 8 , 0", "127.0.0.1", 2048, false},
		{"", "", 0, true},
		{"1,2,3", "", 0, true},
		{"1,2,3,4,5,6,7", "", 0, true},
		{"a,2,3,4,5,6", "", 0, true},
		{"256,1,1,1,1,1", "", 0, true},
		{"-1,1,1,1,1,1", "", 0, true},
		// Порт 0 — не адрес: это зарезервированное значение, а не ephemeral-выбор.
		{"1,2,3,4,0,0", "", 0, true},
	}

	for _, tt := range tests {
		ip, port, err := parsePortArg(tt.arg)
		if tt.wantErr {
			if err == nil {
				t.Errorf("parsePortArg(%q) = %v:%d, want ошибка", tt.arg, ip, port)
			}
			continue
		}
		if err != nil {
			t.Errorf("parsePortArg(%q): %v", tt.arg, err)
			continue
		}
		if ip.String() != tt.wantIP || port != tt.wantPort {
			t.Errorf("parsePortArg(%q) = %s:%d, want %s:%d", tt.arg, ip, port, tt.wantIP, tt.wantPort)
		}
	}
}

func TestExecPORT(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	// Лишний разделитель остаётся в остатке (RFC 2640 §3.1), но parsePortArg
	// терпит пробелы вокруг полей — команда проходит.
	d := e.Exec(ctx, s, "PORT  127,0,0,1,8,0")
	wantCode(t, "PORT  127,0,0,1,8,0", d, FTPCodeCommandCompleted)
	if s.Data == nil {
		t.Fatal("PORT не записал адрес клиента")
	}
	if s.Data.Mode != DataActive {
		t.Errorf("Mode = %d, want DataActive", s.Data.Mode)
	}
	if !s.Data.Ip.Equal(net.ParseIP("127.0.0.1")) || s.Data.Port != 2048 {
		t.Errorf("endpoint = %+v, want 127.0.0.1:2048", s.Data)
	}

	// PORT только запоминается: сокет поднимется на команде передачи.
	if s.listener != nil {
		t.Error("PORT поднял listener — это пассивный режим")
	}

	for _, line := range []string{"PORT 1,2,3", "PORT a,b,c,d,e,f", "PORT 1,2,3,4,0,0", "PORT 1,2,3,4,5,6 extra"} {
		wantCode(t, line, e.Exec(ctx, s, line), FTPCodeSyntaxErrorInParameters)
	}
	// Отсутствие аргумента — 501 по §4.2.2: команда распознана, не хватает
	// параметров.
	wantCode(t, "PORT", e.Exec(ctx, s, "PORT"), FTPCodeSyntaxErrorInParameters)
}

func TestExecPASV(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	d := e.Exec(ctx, s, "PASV")
	wantCode(t, "PASV", d, FTPCodePassiveMode)
	if s.Data == nil || s.Data.Mode != DataPassive {
		t.Fatalf("Data = %+v, want пассивный endpoint", s.Data)
	}
	if s.listener == nil {
		t.Fatal("PASV не поднял сокет: клиент подключится в никуда")
	}

	msg := d.Reply.Messages[0]
	var h1, h2, h3, h4, p1, p2 int
	if _, err := fmt.Sscanf(msg, "Entering Passive Mode (%d,%d,%d,%d,%d,%d).", &h1, &h2, &h3, &h4, &p1, &p2); err != nil {
		t.Fatalf("227 не разбирается по форме §4.2.2: %q (%v)", msg, err)
	}
	got := fmt.Sprintf("%d.%d.%d.%d", h1, h2, h3, h4)
	if got != "127.0.0.1" {
		t.Errorf("227 адрес = %s, want 127.0.0.1 (PublicIp из конфига)", got)
	}
	if port := p1*256 + p2; port != s.Data.Port {
		t.Errorf("227 порт = %d, endpoint = %d: клиент пойдёт не туда", port, s.Data.Port)
	}
	if p1*256+p2 == 0 {
		t.Error("227 сообщает нулевой порт")
	}

	// PASV не принимает параметров: лишнее слово — ошибка аргумента (501).
	wantCode(t, "PASV x", e.Exec(ctx, s, "PASV x"), FTPCodeSyntaxErrorInParameters)
}

// TestExecPORTAfterPASV: смена режима после PASV обязана закрыть прежний сокет,
// иначе висящий listener переживает команду.
func TestExecPORTAfterPASV(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	ln := s.listener
	if ln == nil {
		t.Fatal("нет listener после PASV")
	}

	wantCode(t, "PORT 127,0,0,1,8,0", e.Exec(ctx, s, "PORT 127,0,0,1,8,0"), FTPCodeCommandCompleted)
	if s.listener != nil {
		t.Error("listener остался после PORT")
	}
	if c, err := ln.Accept(); err == nil {
		_ = c.Close()
		t.Error("прежний пассивный сокет не закрыт")
	}
}

// TestExecPASVReplacesListener — тот же инвариант для двух PASV подряд.
func TestExecPASVReplacesListener(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	first := s.listener
	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	second := s.listener

	if first == second {
		t.Fatal("второй PASV вернул тот же сокет")
	}
	if c, err := first.Accept(); err == nil {
		_ = c.Close()
		t.Error("первый listener не закрыт вторым PASV")
	}
	if s.Data.Port == 0 {
		t.Error("endpoint не обновлён")
	}
}

func TestExecPASVNeedsIPv4(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	// 227 описывает только IPv4; без адреса четвёртой версии нужен EPSV (RFC 2428).
	e.ip = nil
	s.Local = net.ParseIP("2001:db8::1")

	d := e.Exec(ctx, s, "PASV")
	wantCode(t, "PASV без IPv4", d, FTPCodeCommandNotImplemented)
	if !strings.Contains(strings.Join(d.Reply.Messages, " "), "EPSV") {
		t.Errorf("227-отказ не упоминает EPSV: %q", d.Reply.Messages)
	}
	if s.Data != nil || s.listener != nil {
		t.Error("отказ оставил endpoint или сокет")
	}
}

// TestExecABORIdle — §4.1.2, случай «передачи нет»: ABOR снимает подготовленный
// канал данных и подтверждается 226 сам. Сокет обязан закрыться: иначе ушедший
// клиент оставит сервер слушающим.
func TestExecABORIdle(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	ln := s.listener
	if ln == nil {
		t.Fatal("нет listener после PASV")
	}

	wantCode(t, "ABOR", e.Exec(ctx, s, "ABOR"), FTPCodeDataConnectionClosed)
	if s.Data != nil {
		t.Errorf("Data = %+v после ABOR, want nil", s.Data)
	}
	if s.listener != nil {
		t.Error("пассивный сокет пережил ABOR")
	}
	if c, err := ln.Accept(); err == nil {
		_ = c.Close()
		t.Error("listener закрыт, но принимает соединения")
	}

	// ABOR не принимает параметров (§4.1.2 — команда без аргумента).
	wantCode(t, "ABOR x", e.Exec(ctx, s, "ABOR x"), FTPCodeSyntaxErrorInParameters)

	// Канала уже нет: повторный ABOR всё равно подтверждается, а не отказывает.
	wantCode(t, "ABOR без канала", e.Exec(ctx, s, "ABOR"), FTPCodeDataConnectionClosed)
}

// TestExecABORDuringTransfer — §4.1.2, случай «передача идёт». Копия стоит на
// канале данных (клиент подключился к 227 и молчит), и в этот момент приходит
// ABOR: команда обязана дойти до движка, оборвать копию закрытием сокета и отдать
// финальный ответ потоку передачи — парой «426» и следом «226».
func TestExecABORDuringTransfer(t *testing.T) {
	e, fsys, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()
	mustLogin(t, e, s, "ivan", "se cret")

	wantCode(t, "TYPE I", e.Exec(ctx, s, "TYPE I"), FTPCodeCommandCompleted)
	wantCode(t, "PASV", e.Exec(ctx, s, "PASV"), FTPCodePassiveMode)
	d := e.Exec(ctx, s, "STOR /in.bin")
	wantCode(t, "STOR /in.bin", d, FTPCodeFileStatusOk)
	if d.Transfer == nil {
		t.Fatal("STOR без Transfer: прерывать нечего")
	}

	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.Data.Port)), 2*time.Second)
	if err != nil {
		t.Fatalf("клиент не подключился к 227: %v", err)
	}
	defer c.Close()

	// Копия в своей goroutine — как её держит транспорт. Пока она не вышла,
	// данные в канал не пишутся, поэтому исход один: ABOR закрыл сокет.
	ack := make(chan []Reply, 1)
	go func() {
		res := e.RunTransfer(ctx, s, d.Transfer)
		rs := e.CompleteTransfer(ctx, s, res)
		d.Transfer.End()
		ack <- rs
	}()

	abor := e.Exec(ctx, s, "ABOR")
	if abor.Reply.Code != 0 {
		t.Errorf("ABOR во время передачи ответил %d, want молчание: итог даёт поток копии", abor.Reply.Code)
	}

	select {
	case rs := <-ack:
		wantCodes(t, "итог прерванной передачи", rs,
			FTPCodeConnectionClosed, FTPCodeDataConnectionClosed)
	case <-time.After(5 * time.Second):
		t.Fatal("копия не вышла: ABOR не закрыл канал данных")
	}

	// Слот свободен: следующий ABOR относится к уже завершившемуся переносу и
	// подтверждается сам (§4.1.2, случай «передачи нет»).
	wantCode(t, "ABOR после передачи", e.Exec(ctx, s, "ABOR"), FTPCodeDataConnectionClosed)
	if got := fsys.content("/in.bin"); got != "" {
		t.Errorf("прерванная передача приняла %q, want пусто", got)
	}
}
