package gnet

import (
	"errors"
	"io"
	"log/slog"
	"time"

	gnetlib "github.com/panjf2000/gnet/v2"

	"ftp-server-go/internal/service/engine"
	"ftp-server-go/internal/service/protocol"
)

// OnBoot случается до первого принятого соединения: здесь отдаётся handle
// движка, без которого остановку не вызвать.
func (s *server) OnBoot(eng gnetlib.Engine) gnetlib.Action {
	s.logS.Info("gnet: engine started", slog.Int64("max_sessions", int64(s.cfg.MaxSessions)))
	s.booted <- eng

	return gnetlib.None
}

func (s *server) OnShutdown(_ gnetlib.Engine) {
	s.logS.Info("gnet: engine shut down")
}

// OnOpen создаёт сессию и goroutine соединения. Приветствие отвечает не здесь, а
// воркер после того, как получит слот: иначе соединение, вставшее в очереди за
// слотом, уже успело бы увидеть 220, как это делает std-транспорт.
func (s *server) OnOpen(c gnetlib.Conn) ([]byte, gnetlib.Action) {
	// LocalAddr и RemoteAddr действительны только внутри callback, поэтому
	// строки снимаются сразу.
	sess := s.engine.OpenSession(c.LocalAddr().String(), c.RemoteAddr().String())
	cn := newConn(c, sess)
	cn.last.Store(time.Now().UnixNano())
	c.SetContext(cn)

	s.live.Add(1)
	s.logC.Info("tcp: client connected", slog.String("address", sess.Remote))

	go s.serve(s.ctx, cn)

	return nil, gnetlib.None
}

// OnTraffic читает вход и отдаёт накопленные ответы. Работу, которая может
// затянуться, передаёт воркеру: цикл, заблокированный одним соединением, стоит
// всем остальным.
func (s *server) OnTraffic(c gnetlib.Conn) gnetlib.Action {
	cn, ok := c.Context().(*conn)
	if !ok {
		return gnetlib.Close
	}

	n, why := cn.scan(c)

	switch why {
	case scanReadError:
		return gnetlib.Close
	case scanLineTooLong:
		// Буфер переполнен до разделителя: тот же ответ, что у std на
		// bufio.ErrBufferFull, и то же закрытие соединения.
		s.logC.Warn("ftp: command line too long")
		s.replyNow(c, cn, engine.Reply{
			Code:     engine.FTPCodeSyntaxErrorCommandNotRecognized,
			Messages: []string{"command line too long"},
		})

		return gnetlib.Close
	case scanTooManyCommands:
		s.logC.Warn("ftp: too many commands queued", slog.Int("queued", maxQueuedCommands))
		s.replyNow(c, cn, engine.Reply{
			Code:     engine.FTPCodeServiceUnavailable,
			Messages: []string{"too many commands in flight"},
		})

		return gnetlib.Close
	}

	if n > 0 {
		select {
		case cn.kick <- struct{}{}:
		default:
			// Воркер уже разбудили: очередь он прочитает целиком.
		}
	}

	return s.flush(c, cn)
}

// flush пишет то, что накопил воркер. Запись идёт отсюда, а не из goroutine
// соединения: Write принадлежит событийному циклу.
func (s *server) flush(c gnetlib.Conn, cn *conn) gnetlib.Action {
	for _, b := range cn.takeOut() {
		for len(b) > 0 {
			w, err := c.Write(b)
			if err != nil || w <= 0 {
				return gnetlib.Close
			}
			b = b[w:]
		}
	}

	if cn.mustClose() {
		return gnetlib.Close
	}

	return gnetlib.None
}

// replyNow отвечает сразу, из цикла: на путях закрытия очередь ждать нечего.
func (s *server) replyNow(c gnetlib.Conn, cn *conn, r engine.Reply) {
	b := protocol.FormatReply(r)
	s.logC.Debug("ftp: reply", slog.String("reply", string(b)))
	cn.reply(b)
	s.flush(c, cn)
}

func (s *server) OnClose(c gnetlib.Conn, err error) gnetlib.Action {
	cn, ok := c.Context().(*conn)
	if !ok {
		return gnetlib.None
	}

	if err != nil && !errors.Is(err, io.EOF) {
		s.logC.Info("ftp: control connection closed",
			slog.String("address", cn.sess.Remote), slog.Any("err", err))
	} else {
		s.logC.Info("tcp: client disconnected", slog.String("address", cn.sess.Remote))
	}

	// Сессия закрывается в serve: там же освобождается слот и сокет канала
	// данных. Здесь только будим воркера и снимаем соединение со счёта —
	// io.EOF у gnet не означает half-close, так что решение о закрытии
	// принимает владелец состояния.
	if cn.markClosed() {
		s.live.Add(-1)
	}

	return gnetlib.None
}
