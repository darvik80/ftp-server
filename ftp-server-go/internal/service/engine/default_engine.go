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
	e.cmd["MODE"] = e.handleMODE
	e.cmd["STRU"] = e.handleSTRU
	e.cmd["NOOP"] = e.handleNOOP
	e.cmd["QUIT"] = e.handleQUIT

	// команды доступные после авторизации
	e.authCmd["PORT"] = e.handlePORT
	e.authCmd["PASV"] = e.handlePASV
	e.authCmd["LIST"] = e.handleLIST
	e.authCmd["PWD"] = e.handlePWD
	e.authCmd["CWD"] = e.handleCWD
	e.authCmd["CDUP"] = e.handleCDUP
}

func (e *defEngine) OpenSession(local, remote string) *Session {
	return &Session{
		ID:     strconv.FormatUint(sessionSeq.Add(1), 10),
		Local:  hostOnly(local),
		Remote: remote,
		Auth:   AuthNone,
		// Состояние нового соединения по умолчанию: каталог — корень, TYPE A,
		// MODE S, STRU F (RFC 959 §5.1).
		Dir:  "/",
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

// parseCommand делит строку на код команды и аргумент. Код регистронезависим
// (RFC 959 §2.2), а всё после первого <SP> — один аргумент целиком, включая
// пробелы (§2.2, RFC 2640 §3.1): имя каталога или пароль с пробелом не должны
// рассыпаться на части. Хвостовой пробел без аргумента даёт пустой остаток, то
// есть «аргумента нет», а не аргумент-пробел.
func (e *defEngine) parseCommand(line string) (string, []string) {
	name, rest, _ := strings.Cut(line, " ")
	if rest == "" {
		return strings.ToUpper(name), nil
	}

	// Код команды регистронезависим (§2.2), карта обработчиков — нет.
	return strings.ToUpper(name), []string{rest}
}

// words дробит аргумент на поля. Разделение — забота команды, а не парсера:
// поля TYPE/MODE/STRU/OPTS разделяются одним или несколькими <SP> (§2.2), поля
// пути, наоборот, значимы (RFC 2640 §3.1).
func words(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	return strings.Fields(args[0])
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

// CloseSession — прощальный ответ для случаев, когда соединение закрывает сервер.
// Клиентский QUIT получает 221 из Exec, поэтому сюда приходят таймаут и остановка
// процесса: по §4.2.2 сервер, закрывающий управляющее соединение сам, отвечает 421.
func (e *defEngine) CloseSession(s *Session, reason CloseReason) Reply {
	switch reason {
	case CloseIdle, CloseShutdown:
		return ReplyByCode(FTPCodeServiceUnavailable)
	default:
		return ReplyByCode(FTPCodeServiceClosing)
	}
}
