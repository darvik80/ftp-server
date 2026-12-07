package engine

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"
)

// deadlineAfter превращает длительность в абсолютный дедлайн. Ноль или меньше —
// нулевой time.Time, а он у SetDeadline снимает ограничение.
func deadlineAfter(d time.Duration) time.Time {
	if d <= 0 {
		return time.Time{}
	}
	return time.Now().Add(d)
}

// dataConn оборачивает сокет данных: дедлайн продлевается на каждый ввод или
// вывод, поэтому ограничивает паузу в передаче, а не её общую длительность.
// Нулевой или отрицательный idle означает «без ограничения».
type dataConn struct {
	net.Conn
	idle time.Duration
}

func (c *dataConn) Read(p []byte) (int, error) {
	if err := c.touch(); err != nil {
		return 0, fmt.Errorf("data read deadline: %w", err)
	}
	return c.Conn.Read(p)
}

func (c *dataConn) Write(p []byte) (int, error) {
	if err := c.touch(); err != nil {
		return 0, fmt.Errorf("data write deadline: %w", err)
	}
	return c.Conn.Write(p)
}

func (c *dataConn) touch() error {
	return c.Conn.SetDeadline(deadlineAfter(c.idle))
}

// passiveAddr разбирает адрес выделенного listener'а для ответа 227.
func passiveAddr(ln net.Listener) (net.IP, int, error) {
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return nil, 0, fmt.Errorf("unexpected passive address %s", ln.Addr())
	}
	return tcpAddr.IP, tcpAddr.Port, nil
}

// listenTCP поднимает слушателя и приводит его к *net.TCPListener: интерфейс
// net.Listener про SetDeadline не знает, окно приёма задаётся конкретному типу.
func listenTCP(hostport string) (*net.TCPListener, error) {
	ln, err := net.Listen("tcp", hostport)
	if err != nil {
		return nil, err
	}

	tcpLn, ok := ln.(*net.TCPListener)
	if !ok {
		_ = ln.Close()
		return nil, fmt.Errorf("unexpected listener type %T", ln)
	}
	return tcpLn, nil
}

// listenPassive выделяет сокет на всех интерфейсах: публичный адрес за NAT на
// машине не поднят, bind на него дал бы EADDRNOTAVAIL. Диапазон портов берётся
// из конфига; без него ядро само выбирает ephemeral-порт.
func (e *defEngine) listenPassive() (*net.TCPListener, error) {
	if e.pasvFrom <= 0 || e.pasvTo < e.pasvFrom {
		tcpLn, err := listenTCP(net.JoinHostPort("", "0"))
		if err != nil {
			return nil, fmt.Errorf("listen passive socket: %w", err)
		}
		return tcpLn, nil
	}

	for port := e.pasvFrom; port <= e.pasvTo; port++ {
		tcpLn, err := listenTCP(net.JoinHostPort("", strconv.Itoa(port)))
		if err == nil {
			return tcpLn, nil
		}
	}

	return nil, fmt.Errorf("no free passive port in %d-%d", e.pasvFrom, e.pasvTo)
}

// openData приводит в действие канал данных по последней воле клиента: PORT —
// подключаемся сами, PASV — принимаем соединение на listener'е из команды.
func (e *defEngine) openData(s *Session) (DataChannel, error) {
	if s.Data == nil {
		return nil, errors.New("no data endpoint: send PORT or PASV")
	}

	switch s.Data.Mode {
	case DataActive:
		addr := net.JoinHostPort(s.Data.Ip.String(), strconv.Itoa(s.Data.Port))
		conn, err := net.DialTimeout("tcp", addr, e.dialTimeout)
		if err != nil {
			return nil, fmt.Errorf("dial data endpoint %s: %w", addr, err)
		}
		return &dataConn{Conn: conn, idle: e.ioTimeout}, nil

	case DataPassive:
		if s.listener == nil {
			return nil, errors.New("passive socket is gone: send PASV again")
		}
		// Дедлайн ставится сейчас, а не на PASV: он абсолютный, а между 227 и
		// командой передачи может пройти сколько угодно времени.
		if err := s.listener.SetDeadline(deadlineAfter(e.acceptTimeout)); err != nil {
			return nil, fmt.Errorf("accept deadline: %w", err)
		}
		conn, err := s.listener.Accept()
		if err != nil {
			return nil, fmt.Errorf("accept data connection: %w", err)
		}
		return &dataConn{Conn: conn, idle: e.ioTimeout}, nil

	default:
		return nil, fmt.Errorf("unsupported data mode %d", s.Data.Mode)
	}
}
