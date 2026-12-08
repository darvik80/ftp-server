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
	e.authCmd["ABOR"] = e.handleABOR
	e.authCmd["PORT"] = e.handlePORT
	e.authCmd["PASV"] = e.handlePASV
	e.authCmd["LIST"] = e.handleLIST
	e.authCmd["NLST"] = e.handleNLST
	e.authCmd["PWD"] = e.handlePWD
	e.authCmd["CWD"] = e.handleCWD
	e.authCmd["CDUP"] = e.handleCDUP
	e.authCmd["RETR"] = e.handleRETR
	e.authCmd["STOR"] = e.handleSTOR
	e.authCmd["APPE"] = e.handleAPPE
	e.authCmd["DELE"] = e.handleDELE
	e.authCmd["MKD"] = e.handleMKD
	e.authCmd["RMD"] = e.handleRMD
	e.authCmd["RNFR"] = e.handleRNFR
	e.authCmd["RNTO"] = e.handleRNTO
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

// unescape2640 расколдовывает экранирование путей RFC 2640 §2.2: «<CR><NUL>»
// означает настоящий CR внутри имени. Одиночный CR или NUL вне пары значимых
// команд не образуют, поэтому кадр отклоняется целиком, а не вырезается:
// молча выбросить байт — значит отдать клиенту не тот путь, о котором он просил.
func unescape2640(line string) (string, bool) {
	if !strings.ContainsRune(line, '\r') && !strings.ContainsRune(line, 0) {
		return line, true
	}

	var b strings.Builder
	b.Grow(len(line))
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\r':
			if i+1 < len(line) && line[i+1] == 0 {
				b.WriteByte('\r')
				i++

				continue
			}

			return "", false
		case 0:
			return "", false
		default:
			b.WriteByte(line[i])
		}
	}

	return b.String(), true
}

func (e *defEngine) Exec(ctx context.Context, s *Session, line string) Decision {
	clean, ok := unescape2640(line)
	if !ok {
		// Последовательность ломается: после испорченного кадра PASS без
		// предшествующего USER быть не может.
		s.LastCommand = ""

		return Decision{Reply: ReplyByCode(FTPCodeSyntaxErrorCommandNotRecognized)}
	}

	d := e.exec(ctx, s, clean)
	if d.Transfer == nil {
		return d
	}

	// Передача без PORT/PASV — ошибка последовательности, а не сети: 5xx,
	// потому что повторять команду без открытого канала бессмысленно.
	if s.Data == nil {
		d.Transfer.closeFiles()
		return Decision{Reply: ReplyByCode(FTPCodeIncorrectSequenceOfCommands), Close: d.Close}
	}

	// Слот передачи занимает сам перенос, а не команда: копия живёт в goroutine
	// транспорта, и ABOR должен находить её, когда Exec уже вернул управление.
	d.Transfer.sess = s
	d.Transfer.slot = s.beginTransfer()

	return d
}

// unimplemented — команды FTP, которые сервер узнаёт, но не делает. Значение —
// требуют ли они входа. §4.2.2 разделяет коды: распознанная, но не сделанная
// команда отвечает 502, неизвестное слово — 500, а вход без учётной записи —
// 530. Без этого списка «RETR» и «FOO» отвечали бы одинаково, хотя клиент по
// первой цифре решает, пробовать ли команду вообще.
var unimplemented = map[string]bool{
	"ACCT": true, "ALLO": true, "AUTH": true,
	"CCC": true, "EPSV": true, "EPRT": true, "LANG": true,
	"MDTM": true, "MFMT": true, "MLSD": true, "MLST": true,
	"PBSZ": true, "PROT": true, "REST": true, "REIN": true,
	"SIZE": true, "SMNT": true, "STAT": true, "STOU": true,
	"XCWD": true, "XCUP": true, "XPWD": true, "XMKD": true, "XRMD": true,
}

func (e *defEngine) exec(ctx context.Context, s *Session, line string) Decision {
	cmd, args := e.parseCommand(line)
	defer func() {
		s.LastCommand = cmd
		// §4.1.1.9: за RNFR должен немедленно следовать RNTO. Вставленная команда
		// пару аннулирует, иначе через десять команд RNTO переименует то, о чём
		// клиент уже забыл. Сама пара расходуется в обработчиках RNFR/RNTO.
		if cmd != "RNFR" && cmd != "RNTO" {
			s.RenameFrom = ""
		}
	}()

	// Пока идёт передача, управляющий поток читается, но команды не исполняются:
	// §4.1.2 ставит закрытие канала и итоговые 226/426 раньше следующего ответа, а
	// состояние сессии в это время занято копией. Исключение — ABOR: он для того и
	// нужен, чтобы прийти посередине передачи.
	if cmd != "ABOR" {
		if a := s.currentTransfer(); a != nil {
			// Отмена контекста выводит из ожидания, а не отменяет команду:
			// соединение всё равно разбирается, и задерживать его копия не может.
			_ = a.wait(ctx)
		}
	}

	if handler, ok := e.cmd[cmd]; ok {
		return handler(ctx, s, args)
	}

	if handler, ok := e.authCmd[cmd]; ok {
		// До входа команда не выполняется: файловые команды завязаны на Home
		// учётки, а движок не знает, чей каталог показывать.
		if s.Auth != AuthOK {
			return Decision{Reply: ReplyByCode(FTPCodeLoginIncorrect)}
		}

		return handler(ctx, s, args)
	}

	if needsAuth, known := unimplemented[cmd]; known {
		if needsAuth && s.Auth != AuthOK {
			return Decision{Reply: ReplyByCode(FTPCodeLoginIncorrect)}
		}

		return Decision{
			Reply: Reply{
				Code:     FTPCodeCommandNotImplemented,
				Messages: []string{"Command not implemented"},
			},
		}
	}

	return Decision{
		Reply: Reply{
			Code:     FTPCodeSyntaxErrorCommandNotRecognized,
			Messages: []string{"Command not recognized"},
		},
	}
}

// RunTransfer открывает канал и прогоняет данные. Сокет закрывается здесь же:
// финальный ответ 226/425/426 по RFC 959 отправляется после закрытия канала.
// Направление выбирает сама передача: Source — это RETR/LIST, Destination — STOR/APPE.
func (e *defEngine) RunTransfer(ctx context.Context, s *Session, t *Transfer) TransferResult {
	// Канал одноразовый: PORT/PASV действительны на одну передачу.
	defer s.CloseData()
	defer t.closeFiles()

	res := TransferResult{Kind: t.Kind}
	inbound := t.Destination != nil
	if !inbound && t.Source == nil {
		res.Status = TransferLocalError
		res.Err = errors.New("transfer has no source")
		return res
	}

	dc, err := e.openData(s)
	if err != nil {
		res.Status = TransferConnFailed
		res.Err = err
		return res
	}
	// Слот узнаёт сокет: с этого момента ABOR способен прервать передачу, просто
	// закрыв канал, — флаг без закрытия копию посередине файла не остановит.
	if t.slot != nil {
		t.slot.attach(dc)
	}
	// Закрытие сокета до закрытия файла: на приёме оно и есть сигнал конца
	// данных, а запись в файл уже завершена — io.Copy прочитал до EOF.
	defer dc.Close()

	var copied int64
	if inbound {
		copied, err = io.Copy(t.Destination, dc)
	} else {
		copied, err = io.Copy(dc, t.Source)
	}
	if err != nil {
		res.Err = fmt.Errorf("data transfer for %q (%d bytes): %w", t.Path, copied, err)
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

// CompleteTransfer — итог передачи после закрытия канала. Ответов может быть два:
// §4.1.2 требует, чтобы передачу, прерванную по ABOR, сервер закрыл парой
// «426 … 226» — первая строка кончает перенос, вторая подтверждает команду.
// Порядок списка и есть порядок на проводе.
func (e *defEngine) CompleteTransfer(ctx context.Context, s *Session, result TransferResult) []Reply {
	head := FTPCodeFileUnavailableLocal
	switch result.Status {
	case TransferDone:
		head = FTPCodeDataConnectionClosed
	case TransferConnFailed:
		head = FTPCodeDataConnectionUnavailable
	case TransferAborted:
		head = FTPCodeConnectionClosed
	}

	rs := []Reply{ReplyByCode(head)}
	// Клиент, успевший послать ABOR, обязан получить подтверждение, каким бы ни
	// оказался исход копии, — кроме случая, когда 226 уже и есть этот исход.
	if a := s.currentTransfer(); a != nil && a.wasAborted() && head != FTPCodeDataConnectionClosed {
		rs = append(rs, ReplyByCode(FTPCodeDataConnectionClosed))
	}

	return rs
}

// AbortTransfer останавливает канал данных. True — передача была активной: её
// итог (426 и подтверждение 226) отдаёт goroutine копии, и команде отвечать нечем.
// False — переноса нет: снимается подготовленный PORT/PASV, и ABOR подтверждается
// сам (§4.1.2, случай «transfer not in progress»). Метод нужен и транспорту: при
// разрыве управляющего соединения копию тоже будит закрытие сокета.
func (e *defEngine) AbortTransfer(s *Session) bool {
	if a := s.currentTransfer(); a != nil {
		a.abort()

		return true
	}
	s.CloseData()

	return false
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
