package engine

import (
	"context"
	"errors"
	"fmt"
	"ftp-server-go/internal/config"
	"ftp-server-go/internal/service/engine/account"
	"ftp-server-go/internal/service/engine/filesystem"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// sessionSeq нумерует сессии внутри процесса: постоянный «123» не позволяет
// различить соединения в журнале.
var sessionSeq atomic.Uint64

type defEngine struct {
	cmd     map[string]FtpHandler
	authCmd map[string]FtpHandler

	ip  net.IP
	acc account.Accounts
	fs  filesystem.Filesystem

	pasvFrom      int
	pasvTo        int
	dialTimeout   time.Duration
	acceptTimeout time.Duration
	ioTimeout     time.Duration
}

func NewDefaultEngine(cfg *config.Config, acc account.Accounts, fs filesystem.Filesystem) Engine {
	return &defEngine{
		cmd:     map[string]FtpHandler{},
		authCmd: make(map[string]FtpHandler),
		acc:     acc,
		fs:      fs,
		ip:      net.ParseIP(cfg.Server.PublicIp),

		pasvFrom:      cfg.Server.PassiveFrom,
		pasvTo:        cfg.Server.PassiveTo,
		dialTimeout:   time.Duration(cfg.Server.DataDialTimeout) * time.Second,
		acceptTimeout: time.Duration(cfg.Server.DataAcceptTimeout) * time.Second,
		ioTimeout:     time.Duration(cfg.Server.DataIoTimeout) * time.Second,
	}
}

func (e *defEngine) RegisterCommands() {
	// rfc 959
	e.cmd["USER"] = e.handleUSER
	e.cmd["PASS"] = e.handlePASS
	e.cmd["HELP"] = e.handleHELP
	e.cmd["FEAT"] = e.handleFEAT
	e.cmd["SYST"] = e.handleSYST
	// OPTS идёт в паре с FEAT и до входа: клиенты согласуют UTF8 в handshake.
	e.cmd["OPTS"] = e.handleOPTS
	// Тип представления не зависит от учётной записи, поэтому доступен и до входа.
	e.cmd["TYPE"] = e.handleTYPE

	// команды доступные после авторизации
	e.authCmd["PORT"] = e.handlePORT
	e.authCmd["PASV"] = e.handlePASV
	e.authCmd["LIST"] = e.handleLIST
	e.authCmd["PWD"] = e.handlePWD
}

func (e *defEngine) OpenSession(local, remote string) *Session {
	return &Session{
		ID:     strconv.FormatUint(sessionSeq.Add(1), 10),
		Local:  hostOnly(local),
		Remote: remote,
		Auth:   AuthNone,
		// Состояние нового соединения по умолчанию: TYPE A, MODE S, STRU F.
		Repr: Representation{Type: 'A', Mode: 'S', Stru: 'F'},
	}
}

// hostOnly разбирает адрес вида host:port в чистый адрес.
func hostOnly(addr string) net.IP {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	return net.ParseIP(addr)
}

func (e *defEngine) Greet(s *Session) Reply {
	return Reply{
		Code:     FTPCodeServiceReady,
		Messages: []string{"Service ready"},
	}
}

func (e *defEngine) parseCommand(line string) (string, []string) {
	args := strings.Split(line, " ")
	return args[0], args[1:]
}

func (e *defEngine) Exec(ctx context.Context, s *Session, line string) Decision {
	d := e.exec(ctx, s, line)
	if d.Transfer == nil {
		return d
	}

	// Передача без PORT/PASV — ошибка последовательности, а не сети: 5xx,
	// потому что повторять команду без открытого канала бессмысленно.
	if s.Data == nil {
		d.Transfer.closeFiles()
		return Decision{Reply: ReplyByCode(FTPCodeIncorrectSequenceOfCommands), Close: d.Close}
	}

	return d
}

func (e *defEngine) exec(ctx context.Context, s *Session, line string) Decision {
	cmd, args := e.parseCommand(line)
	defer func() {
		s.LastCommand = cmd
	}()

	if handler, ok := e.cmd[cmd]; ok {
		return handler(ctx, s, args)
	}

	if s.Auth == AuthOK {
		if handler, ok := e.authCmd[cmd]; ok {
			return handler(ctx, s, args)
		}
	}
	return Decision{
		Reply: Reply{
			Code:     FTPCodeCommandNotImplemented,
			Messages: []string{"Command not implemented"},
		},
	}
}

// RunTransfer открывает канал и прогоняет данные. Сокет закрывается здесь же:
// финальный ответ 226/425/426 по RFC 959 отправляется после закрытия канала.
func (e *defEngine) RunTransfer(ctx context.Context, s *Session, t *Transfer) TransferResult {
	// Канал одноразовый: PORT/PASV действительны на одну передачу.
	defer s.CloseData()
	defer t.closeFiles()

	res := TransferResult{Kind: t.Kind}
	if t.Source == nil {
		res.Status = TransferLocalError
		res.Err = errors.New("transfer source is not set")
		return res
	}

	dc, err := e.openData(s)
	if err != nil {
		res.Status = TransferConnFailed
		res.Err = err
		return res
	}
	defer dc.Close()

	if _, err := io.Copy(dc, t.Source); err != nil {
		res.Err = fmt.Errorf("data transfer for %q: %w", t.Path, err)
		// Обрыв на стороне сети или отмена контекста — 426, локальная ошибка
		// читателя (каталог пропал в середине) — 451.
		var netErr net.Error
		if ctx.Err() != nil || errors.As(err, &netErr) {
			res.Status = TransferAborted
		} else {
			res.Status = TransferLocalError
		}
	}

	return res
}

func (e *defEngine) CompleteTransfer(ctx context.Context, s *Session, result TransferResult) Reply {
	switch result.Status {
	case TransferDone:
		return ReplyByCode(FTPCodeDataConnectionClosed)
	case TransferConnFailed:
		return ReplyByCode(FTPCodeDataConnectionUnavailable)
	case TransferAborted:
		return ReplyByCode(FTPCodeConnectionClosed)
	default:
		return ReplyByCode(FTPCodeFileUnavailableLocal)
	}
}

func (e *defEngine) CloseSession(s *Session, reason CloseReason) Reply {
	return Reply{
		Code:     FTPCodeServiceClosing,
		Messages: []string{"Service closing"},
	}
}
