package std

import (
	"bufio"
	"context"
	"errors"
	"ftp-server-go/internal/config"
	"ftp-server-go/internal/service"
	"ftp-server-go/internal/service/engine"
	"ftp-server-go/internal/service/protocol"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// shutdownGrace — запас на дозапись перед принудительным закрытием сокета
// остановленного процесса.
const shutdownGrace = 2 * time.Second

type server struct {
	cfg    *config.ServerConfig
	engine engine.Engine
	logS   *slog.Logger
	logC   *slog.Logger
}

func NewServer(log *slog.Logger, cfg *config.Config, e engine.Engine) service.Service {
	return &server{
		cfg:    &cfg.Server,
		engine: e,
		logS:   log.With("logger", "ftp-server"),
		logC:   log.With("logger", "ftp-client"),
	}
}

func (s *server) Name() string {
	return "ftp-server"
}

func (s *server) Run(ctx context.Context) error {
	var lc net.ListenConfig

	s.logS.Info("tcp: listening", slog.String("address", s.cfg.Address), slog.Int("port", s.cfg.Port))

	l, err := lc.Listen(ctx, "tcp", s.cfg.Address+":"+strconv.Itoa(s.cfg.Port))
	if err != nil {
		return err
	}

	go func() {
		<-ctx.Done()
		s.logS.Info("tcp: closing listener...")
		l.Close()
	}()

	guard := make(chan struct{}, s.cfg.MaxSessions)
	var connWG sync.WaitGroup
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return err
		}

		// wait free sessions
		if !acquire(ctx, guard) {
			_ = conn.Close()
			break
		}

		connWG.Add(1)
		go func(c net.Conn) {
			defer func() {
				connWG.Done()
				<-guard
			}()
			s.handleConnection(ctx, c)
		}(conn)
	}

	s.logS.Info("tcp: waiting for active connections to complete...")
	connWG.Wait()
	s.logS.Info("tcp: all connections closed.")

	return nil
}

func (s *server) Stop(ctx context.Context) error {
	return nil
}

func (s *server) handleConnection(ctx context.Context, c net.Conn) {
	defer func() {
		s.logC.Info("tcp: client disconnected", slog.String("address", c.RemoteAddr().String()))
		_ = c.Close()
	}()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			// Просроченный дедлайн, а не Close: чтение возвращается, сторона
			// записи остаётся живой, и цикл успевает отдать прощальный 421,
			// которого RFC 959 §4.2.2 требует от сервера. CloseRead на Windows
			// зависшее чтение не будит — ответ пришёл бы только по простою.
			_ = c.SetReadDeadline(time.Now())
			// Принудительное закрытие — страховка: из записи в мёртвый сокет
			// дедлайн не выводит, а Wait по соединениям должен вернуться.
			time.AfterFunc(shutdownGrace, func() { _ = c.Close() })
		case <-done:
		}
	}()

	s.logC.Info("tcp: client connected", slog.String("address", c.RemoteAddr().String()))

	sess := s.engine.OpenSession(c.LocalAddr().String(), c.RemoteAddr().String())
	// Клиент, ушедший между PASV и командой передачи, не должен оставить
	// слушать сокет.
	defer sess.CloseData()

	// Копия идёт в своей goroutine, иначе поток команд встанет вместе с ней и
	// ABOR до сервера не дойдёт. Уходя, соединение обязало бы её разорвать и
	// дождаться: CloseData ниже закрывает listener, который передача ещё держит.
	var xfer sync.WaitGroup
	defer func() {
		s.engine.AbortTransfer(sess)
		xfer.Wait()
	}()

	br := bufio.NewReaderSize(c, protocol.MaxCommandBytes)
	if err := s.reply(c, s.engine.Greet(sess)); err != nil {
		return
	}

	for {
		err := c.SetReadDeadline(time.Now().Add(time.Duration(s.cfg.IdleTimeout) * time.Second))
		if err != nil {
			s.logC.Error("ftp: set read deadline", slog.Any("err", err))
			return
		}
		// ReadSlice, а не ReadString: второй добирает результат за пределы
		// буфера, поэтому строка без разделителя росла бы до свободной памяти,
		// а «command line too long» не наступал бы вовсе.
		chunk, err := br.ReadSlice('\n')
		line := string(chunk)
		if err != nil {
			var ne net.Error
			switch {
			case errors.Is(err, bufio.ErrBufferFull):
				_ = s.reply(c, engine.Reply{
					Code:     engine.FTPCodeSyntaxErrorCommandNotRecognized,
					Messages: []string{"command line too long"},
				})
				s.logC.Warn("ftp: command line too long", slog.Int("bytes", len(line)))
			case errors.Is(err, io.EOF):
				s.logC.Info("ftp: client closed the connection")
			// Проверяется до ветки таймаута: остановка будит чтение именно
			// просроченным дедлайном.
			case ctx.Err() != nil:
				s.logC.Info("ftp: session interrupted by shutdown")
				_ = s.reply(c, s.engine.CloseSession(sess, engine.CloseShutdown))
			case errors.As(err, &ne) && ne.Timeout():
				s.logC.Info("ftp: idle timeout")
				_ = s.reply(c, s.engine.CloseSession(sess, engine.CloseIdle))
			default:
				s.logC.Error("ftp: read failed", slog.Any("err", err))
			}
			return
		}

		// NVT ASCII допускает телеНет-команды в том же потоке (RFC 854), а
		// RFC 959 требует от сервера их игнорировать: клиент или промежуточный
		// прокси дописывает «IAC WILL ECHO» в строку команды.
		cmd := strings.TrimRight(protocol.StripTelnetIAC(line), "\r\n")
		if cmd == "" {
			if err := s.reply(c, engine.Reply{
				Code:     engine.FTPCodeSyntaxErrorInParameters,
				Messages: []string{"empty command"},
			}); err != nil {
				return
			}
			continue
		}

		s.logC.Debug("ftp: command", slog.String("cmd", cmd))
		d := s.engine.Exec(ctx, sess, cmd)
		if err := s.reply(c, d.Reply); err != nil {
			// 150 не ушёл, канал не откроется и RunTransfer не вызовется: файлы
			// передачи закрываются здесь, иначе дескриптор останется висеть.
			if d.Transfer != nil {
				d.Transfer.Discard()
			}

			return
		}

		// Transfer != nil означает, что первый ответ уже ушёл клиенту: теперь
		// обязательна вторая строка — итог передачи после закрытия канала. Она
		// пишется из goroutine копии, а поток команд тем временем читается: только
		// так ABOR заставает передачу, а не приходит после неё.
		if d.Transfer != nil {
			xfer.Add(1)
			go func(t *engine.Transfer) {
				defer xfer.Done()

				res := s.engine.RunTransfer(ctx, sess, t)
				if res.Err != nil {
					s.logC.Warn("ftp: data transfer failed",
						slog.String("cmd", cmd), slog.Any("err", res.Err))
				}

				err := s.replyAll(c, s.engine.CompleteTransfer(ctx, sess, res))
				// Слот освобождается после записи: следующая команда может быть
				// прочитана параллельно, но исполнится только когда итог ушёл.
				t.End()
				if err != nil {
					s.logC.Warn("ftp: transfer reply failed", slog.String("cmd", cmd), slog.Any("err", err))
				}
			}(d.Transfer)
		}

		if d.Close {
			return
		}
	}
}

func acquire(ctx context.Context, guard chan struct{}) bool {
	select {
	case guard <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *server) reply(w io.Writer, reply engine.Reply) error {
	b := protocol.FormatReply(reply)
	if len(b) == 0 {
		// Молчание ABOR посередине передачи: писать нечего, и пустая запись не
		// должна выглядеть как оборванное соединение.
		return nil
	}
	s.logC.Debug("ftp: reply", slog.String("reply", string(b)))

	_, err := w.Write(b)
	return err
}

// replyAll отдаёт группу ответов одной записью: пару 426 + 226 из RFC 959 §4.1.2
// клиент должен получить целиком и в этом порядке.
func (s *server) replyAll(w io.Writer, replies []engine.Reply) error {
	b := protocol.FormatReplies(replies)
	if len(b) == 0 {
		return nil
	}
	s.logC.Debug("ftp: reply", slog.String("reply", string(b)))

	_, err := w.Write(b)
	return err
}
