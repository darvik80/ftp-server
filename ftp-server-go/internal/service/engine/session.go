package engine

import (
	"net"
	"path"
	"strings"
	"sync"
)

type AuthState int

const (
	AuthNone AuthState = iota
	AuthNeedPass
	AuthOK
)

type DataMode int

const (
	DataNone DataMode = iota
	DataActive
	DataPassive
)

type Representation struct {
	Type byte // 'A' или 'I'; старт — 'A'
	Mode byte // 'S'
	Stru byte // 'F'
}

type DataEndpoint struct {
	Mode DataMode
	Ip   net.IP
	Port int
}

type Session struct {
	ID     string
	Local  net.IP // адрес, на котором принято управляющее соединение; нужен для PASV без PublicIp
	Remote string

	Auth     AuthState
	User     string
	Home     string // подкаталог учётки внутри корня filesystem; пустой — общий корень
	CanWrite bool

	Dir  string // текущий каталог в FTP-представлении: путь от корня сессии, всегда нормализованный
	Repr Representation

	Data       *DataEndpoint    // последний PORT или PASV
	listener   *net.TCPListener // сокет PASV: открывается на команде, расходуется на передаче
	RenameFrom string           // путь после RNFR, пока не пришёл RNTO

	LastCommand string

	// xfer — активная передача. Копия идёт в goroutine транспорта, поток команд
	// читается параллельно (иначе ABOR не дошёл бы), поэтому поле смотрят из двух
	// потоков и только под xferMu; nil — передачи нет.
	xferMu sync.Mutex
	xfer   *activeTransfer
}

// resolve превращает аргумент команды в FTP-путь: абсолютный отсчитывается от
// корня сессии, относительный — от текущего каталога (RFC 959, приложение II).
// Побег за корень гасится формой пути: Dir всегда нормализован и абсолютен, а
// path.Clean для «/..» даёт «/», ничего над корнем не существует.
func (s *Session) resolve(arg string) string {
	if !strings.HasPrefix(arg, "/") {
		arg = s.Dir + "/" + arg
	}
	return path.Clean(arg)
}

// realPath переводит FTP-видимый путь в аргумент filesystem: клиент сидит в
// Home, наружу уходит Home + путь. Пустой Home — видимость совпадает с корнем
// файловой системы.
func (s *Session) realPath(ftpPath string) string {
	return path.Join(s.Home, ftpPath)
}

// setListener закрывает предыдущий пассивный сокет: PORT после PASV (и второй
// PASV подряд) не оставляет висящий listener.
func (s *Session) setListener(ln *net.TCPListener) {
	if s.listener != nil && s.listener != ln {
		_ = s.listener.Close()
	}
	s.listener = ln
}

// beginTransfer занимает слот активной передачи и возвращает его. Вызывается
// ровно один раз на команду передачи: вторая начнётся не раньше, чем первая
// отдаст итоговый ответ, — exec ждёт завершения переноса.
func (s *Session) beginTransfer() *activeTransfer {
	s.xferMu.Lock()
	defer s.xferMu.Unlock()

	s.xfer = &activeTransfer{done: make(chan struct{})}

	return s.xfer
}

// currentTransfer — передача, идущая сейчас, либо nil.
func (s *Session) currentTransfer() *activeTransfer {
	s.xferMu.Lock()
	defer s.xferMu.Unlock()

	return s.xfer
}

// endTransfer освобождает слот. Освобождается только собственный слот: если его
// уже заняла другая передача, чужую трогать нельзя.
func (s *Session) endTransfer(a *activeTransfer) {
	s.xferMu.Lock()
	defer s.xferMu.Unlock()

	if s.xfer == a {
		s.xfer = nil
	}
}

// CloseData вызывается по окончании передачи и при разрыве управляющего
// соединения: канал данных одноразовый, следующая команда передачи обязана
// получить новый PORT/PASV, иначе сервер будет слушать не того клиента.
func (s *Session) CloseData() {
	s.Data = nil
	s.setListener(nil)
}
