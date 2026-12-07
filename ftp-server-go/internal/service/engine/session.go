package engine

import (
	"net"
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
	Home     string // абсолютный корень пользователя, уже проверенный
	CanWrite bool

	Dir  string // относительный каталог внутри Home
	Repr Representation

	Data       *DataEndpoint    // последний PORT или PASV
	listener   *net.TCPListener // сокет PASV: открывается на команде, расходуется на передаче
	RenameFrom string           // путь после RNFR, пока не пришёл RNTO

	LastCommand string
}

// setListener закрывает предыдущий пассивный сокет: PORT после PASV (и второй
// PASV подряд) не оставляет висящий listener.
func (s *Session) setListener(ln *net.TCPListener) {
	if s.listener != nil && s.listener != ln {
		_ = s.listener.Close()
	}
	s.listener = ln
}

// CloseData вызывается по окончании передачи и при разрыве управляющего
// соединения: канал данных одноразовый, следующая команда передачи обязана
// получить новый PORT/PASV, иначе сервер будет слушать не того клиента.
func (s *Session) CloseData() {
	s.Data = nil
	s.setListener(nil)
}
