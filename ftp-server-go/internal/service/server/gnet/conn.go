package gnet

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gnetlib "github.com/panjf2000/gnet/v2"

	"ftp-server-go/internal/service/engine"
	"ftp-server-go/internal/service/protocol"
)

// scanWhy — почему разбор строки остановился.
type scanWhy int

const (
	scanOK scanWhy = iota
	scanReadError
	scanLineTooLong
	scanTooManyCommands
)

// conn — состояние одного управляющего соединения. gnet не даёт блокирующего
// чтения, поэтому незавершённая строка, очередь команд и очередь ответов живут
// между callbacks здесь.
//
// Поля под mu трогает и событийный цикл (callback), и goroutine соединения,
// поэтому доступ к ним только через методы.
type conn struct {
	gc   gnetlib.Conn
	sess *engine.Session

	mu      sync.Mutex
	partial []byte   // недочитанный хвост строки команды
	queue   []string // команды, ожидающие воркера
	out     [][]byte // ответы, ожидающие записи владельцем
	closing bool     // закрыть соединение, когда отданы накопленные ответы

	kick   chan struct{} // в очереди появилась команда
	done   chan struct{} // соединение разорвано (OnClose)
	closed atomic.Bool   // done уже закрыт: OnClose обязан сработать один раз

	// xfer — goroutine копии данных. Она нужна, чтобы поток команд читался
	// во время передачи: иначе ABOR приходил бы только после её конца.
	xfer sync.WaitGroup

	last atomic.Int64 // unix-наносекунды последнего принят байта команды
}

func newConn(c gnetlib.Conn, sess *engine.Session) *conn {
	return &conn{
		gc:   c,
		sess: sess,
		kick: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
}

// scan вычитает доступные байты и выделяет полные строки команд. Вызывается из
// событийного цикла, поэтому читает вход до конца: в режиме, где готовность
// приходит «фронтом», оставленные в буфере данные могут не дождаться следующего
// события.
func (cn *conn) scan(c gnetlib.Conn) (int, scanWhy) {
	cn.mu.Lock()
	defer cn.mu.Unlock()

	lines := 0
	for {
		avail := c.InboundBuffered()
		if avail == 0 {
			return lines, scanOK
		}

		room := protocol.MaxCommandBytes - len(cn.partial)
		if avail > room {
			avail = room
		}

		// Peek отдаёт заимствованный срез: он живёт до Discard, поэтому байты
		// копируются в partial, а не сохраняются напрямую.
		data, err := c.Peek(avail)
		if err != nil {
			return lines, scanReadError
		}
		cn.partial = append(cn.partial, data...)

		if _, err := c.Discard(avail); err != nil {
			return lines, scanReadError
		}

		for {
			i := bytes.IndexByte(cn.partial, '\n')
			if i < 0 {
				break
			}
			if len(cn.queue) >= maxQueuedCommands {
				return lines, scanTooManyCommands
			}
			cn.queue = append(cn.queue, string(cn.partial[:i+1]))
			cn.partial = cn.partial[i+1:]
			lines++
		}

		if len(cn.partial) >= protocol.MaxCommandBytes {
			return lines, scanLineTooLong
		}
	}
}

func (cn *conn) pop() (string, bool) {
	cn.mu.Lock()
	defer cn.mu.Unlock()

	if len(cn.queue) == 0 {
		return "", false
	}
	line := cn.queue[0]
	cn.queue = cn.queue[1:]

	return line, true
}

// reply кладёт собранный ответ в исходящую очередь: пишет её владелец
// соединения, а не воркер.
func (cn *conn) reply(b []byte) {
	cn.mu.Lock()
	cn.out = append(cn.out, b)
	cn.mu.Unlock()
}

func (cn *conn) takeOut() [][]byte {
	cn.mu.Lock()
	defer cn.mu.Unlock()

	out := cn.out
	cn.out = nil

	return out
}

// requestClose помечает соединение к закрытию — после того, как цикл сольёт
// исходящую очередь, чтобы итоговый ответ не потерялся.
func (cn *conn) requestClose() {
	cn.mu.Lock()
	cn.closing = true
	cn.mu.Unlock()
}

func (cn *conn) mustClose() bool {
	cn.mu.Lock()
	defer cn.mu.Unlock()

	return cn.closing
}

// markClosed будит воркера и возвращает true ровно один раз — на том вызове,
// который действительно закрыл соединение. Счётчик живых соединений списывается
// по этому же признаку: OnClose — единственное место, где известно, что байты
// отданы и сокет закрыт.
func (cn *conn) markClosed() bool {
	if !cn.closed.CompareAndSwap(false, true) {
		return false
	}
	close(cn.done)

	return true
}

func (cn *conn) idleFor(d time.Duration) bool {
	return time.Since(time.Unix(0, cn.last.Load())) >= d
}

// serve — goroutine соединения. Всё, что способно заблокироваться (обращение к
// базе на USER/PASS, копирование канала данных), выполняется здесь: блокировка
// внутри callback остановила бы все соединения этого событийного цикла.
//
// Слот освобождается здесь, а счётчик живых соединений списывается в OnClose:
// остановка ждёт, пока накопленные ответы уйдут в сокет, а это достоверно
// известно только после закрытия.
func (s *server) serve(ctx context.Context, cn *conn) {
	defer func() {
		// Копия живёт своей goroutine, поэтому уходя воркер обязан её разбудить и
		// дождаться: CloseData закрывает пассивный listener, который передача ещё
		// держит, а слот освобождается, только когда байты отданы.
		s.engine.AbortTransfer(cn.sess)
		cn.xfer.Wait()
		<-s.slots
		cn.sess.CloseData()
	}()

	if !s.acquire() {
		s.logC.Info("gnet: session slot unavailable", slog.String("address", cn.sess.Remote))
		cn.requestClose()
		s.wake(cn)

		return
	}

	s.send(cn, s.engine.Greet(cn.sess))

	// Таймаут простоя считает воркер: у gnet нет дедлайна на чтение (SetReadDeadline
	// отвечает ErrUnsupportedOp), а OnTick относится к циклу, а не к соединению.
	// Секундная гранулярность видна только на пороге; семантика та же, что у
	// std с SetReadDeadline — время обработки команды в простой не входит.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	idle := time.Duration(s.cfg.IdleTimeout) * time.Second

	for {
		if line, ok := cn.pop(); ok {
			cn.last.Store(time.Now().UnixNano())
			if !s.handle(ctx, cn, line) {
				return
			}

			continue
		}

		select {
		case <-cn.kick:
		case <-cn.done:
			// Клиент оборвал соединение сам: по CloseSession ответ не слать.
			return
		case <-tick.C:
			if cn.idleFor(idle) {
				s.logC.Info("ftp: idle timeout", slog.String("address", cn.sess.Remote))
				s.send(cn, s.engine.CloseSession(cn.sess, engine.CloseIdle))
				cn.requestClose()

				return
			}
		case <-s.stop:
			s.logC.Info("ftp: session interrupted by shutdown", slog.String("address", cn.sess.Remote))
			s.send(cn, s.engine.CloseSession(cn.sess, engine.CloseShutdown))
			cn.requestClose()

			return
		}
	}
}

// handle исполняет одну команду. False означает, что соединение дальше держать
// не нужно (QUIT или ответ класса 421).
func (s *server) handle(ctx context.Context, cn *conn, raw string) bool {
	// NVT ASCII допускает телеНет-команды в том же потоке (RFC 854), а RFC 959
	// требует от сервера их игнорировать.
	cmd := strings.TrimRight(protocol.StripTelnetIAC(raw), "\r\n")
	if cmd == "" {
		s.send(cn, engine.Reply{
			Code:     engine.FTPCodeSyntaxErrorInParameters,
			Messages: []string{"empty command"},
		})

		return true
	}

	s.logC.Debug("ftp: command", slog.String("cmd", cmd))
	d := s.engine.Exec(ctx, cn.sess, cmd)
	s.send(cn, d.Reply)

	// Transfer != nil означает, что первый ответ уже ушёл клиенту: теперь
	// обязательна вторая строка — итог передачи после закрытия канала. Копия
	// уходит в goroutine, чтобы поток команд читался параллельно: только так ABOR
	// заставает передачу, а не приходит после неё.
	if d.Transfer != nil {
		cn.xfer.Add(1)
		go func(t *engine.Transfer) {
			defer cn.xfer.Done()

			res := s.engine.RunTransfer(ctx, cn.sess, t)
			if res.Err != nil {
				s.logC.Warn("ftp: data transfer failed",
					slog.String("cmd", cmd), slog.Any("err", res.Err))
			}

			s.sendAll(cn, s.engine.CompleteTransfer(ctx, cn.sess, res))
			// Слот освобождается после того, как итог попал в исходящую очередь:
			// следующая команда исполнится, только когда 226/426 уже за ней.
			t.End()
		}(d.Transfer)
	}

	if d.Close {
		cn.requestClose()

		return false
	}

	return true
}

// send форматирует ответ и будит цикл, который его запишет.
func (s *server) send(cn *conn, r engine.Reply) {
	b := protocol.FormatReply(r)
	if len(b) == 0 {
		// Молчание ABOR посередине передачи: в очередь кладётся ответ, а не пустота.
		return
	}
	s.logC.Debug("ftp: reply", slog.String("reply", string(b)))
	cn.reply(b)
	s.wake(cn)
}

// sendAll кладёт группу ответов одним элементом очереди. Порядок 426 + 226 из
// §4.1.2 задаётся порядком записей, и вставить между ними чужой ответ невозможно:
// пишут в сокет только отсюда и из flush, а очередь под мьютексом.
func (s *server) sendAll(cn *conn, replies []engine.Reply) {
	b := protocol.FormatReplies(replies)
	if len(b) == 0 {
		return
	}
	s.logC.Debug("ftp: reply", slog.String("reply", string(b)))
	cn.reply(b)
	s.wake(cn)
}

// wake передаёт запись владельцу соединения: Write и Writev разрешено вызывать
// только из событийного цикла, к которому соединение принадлежит.
func (s *server) wake(cn *conn) {
	if err := cn.gc.Wake(nil); err != nil {
		s.logC.Debug("gnet: wake failed", slog.Any("err", err))
	}
}
