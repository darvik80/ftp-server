package server

import (
	"bufio"
	"context"
	"errors"
	"ftp-server-go/internal/config"
	"ftp-server-go/internal/service"
	"ftp-server-go/internal/service/engine"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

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
			_ = c.Close()
		case <-done:
		}
	}()

	s.logC.Info("tcp: client connected", slog.String("address", c.RemoteAddr().String()))

	sess := s.engine.OpenSession(c.LocalAddr().String(), c.RemoteAddr().String())
	// Клиент, ушедший между PASV и командой передачи, не должен оставить
	// слушать сокет.
	defer sess.CloseData()

	br := bufio.NewReaderSize(c, 2048)
	if err := s.reply(c, s.engine.Greet(sess)); err != nil {
		return
	}

	for {
		err := c.SetReadDeadline(time.Now().Add(time.Duration(s.cfg.IdleTimeout) * time.Second))
		if err != nil {
			s.logC.Error("ftp: set read deadline", slog.Any("err", err))
			return
		}
		line, err := br.ReadString('\n')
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
		cmd := strings.TrimRight(stripTelnetIAC(line), "\r\n")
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
			return
		}

		// Transfer != nil означает, что первый ответ уже ушёл клиенту: теперь
		// обязательна вторая строка — итог передачи после закрытия канала.
		if d.Transfer != nil {
			res := s.engine.RunTransfer(ctx, sess, d.Transfer)
			if res.Err != nil {
				s.logC.Warn("ftp: data transfer failed",
					slog.String("cmd", sess.LastCommand), slog.Any("err", res.Err))
			}
			if err := s.reply(c, s.engine.CompleteTransfer(ctx, sess, res)); err != nil {
				return
			}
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
	var builder strings.Builder
	code := strconv.Itoa(int(reply.Code))

	lines := reply.Messages
	if len(lines) == 0 {
		lines = []string{engine.MsgByCode(reply.Code)}
	}

	// Многострочность определяется не только Body: RFC 959 §4.2 требует, чтобы
	// каждое продолжение начиналось с кода и дефиса. Иначе первой строки нет
	// вовсе, и клиент не видит начала ответа.
	multi := len(lines) > 1 || len(reply.Body) > 0

	for _, line := range lines {
		builder.WriteString(code)
		if multi {
			builder.WriteString("-")
		} else {
			builder.WriteString(" ")
		}
		builder.WriteString(line)
		builder.WriteString("\r\n")
	}

	for _, b := range reply.Body {
		// Строки данных FEAT и HELP — ровно с одним ведущим пробелом.
		builder.WriteString(" ")
		builder.WriteString(b)
		builder.WriteString("\r\n")
	}

	// Терминатор «<code> End» нужен только многострочному ответу, и принадлежит
	// он, а не ответу целиком: каждая строка уже оканчивается на <CRLF> (§4.2),
	// иначе однозначное сообщение получает пустую строку хвостом, и клиент,
	// читающий ответы построчно, принимает её за начало следующего.
	if multi {
		builder.WriteString(code)
		builder.WriteString(" End\r\n")
	}

	str := builder.String()
	_, err := w.Write([]byte(str))
	s.logC.Debug("ftp: reply", slog.String("reply", str))

	return err
}
