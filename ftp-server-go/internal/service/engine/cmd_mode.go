package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

func parsePortArg(arg string) (net.IP, int, error) {
	parts := strings.Split(arg, ",")
	if len(parts) != 6 {
		return nil, 0, fmt.Errorf("want 6 fields, got %d", len(parts))
	}
	var b [6]int
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < 0 || n > 255 {
			return nil, 0, fmt.Errorf("field %d: invalid byte %q", i+1, p)
		}
		b[i] = n
	}
	ip := net.IPv4(byte(b[0]), byte(b[1]), byte(b[2]), byte(b[3]))
	port := b[4]*256 + b[5]
	if port == 0 {
		return nil, 0, errors.New("port 0 is not allowed")
	}
	return ip, port, nil
}

func (e *defEngine) handlePORT(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	ip, port, err := parsePortArg(args[0])
	if err != nil {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	// PORT только запоминается: подключение к клиенту делается на команде
	// передачи, иначе адрес устареет, а сокет будет висеть открытым.
	s.Data = &DataEndpoint{
		Mode: DataActive,
		Ip:   ip,
		Port: port,
	}
	s.setListener(nil)

	return Decision{
		Reply: ReplyByCode(FTPCodeCommandCompleted),
	}
}

func (e *defEngine) handlePASV(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	// Публичный адрес из конфига важнее локального: за NAT listener слушает
	// внутренний интерфейс, а клиенту нужно отправить внешний.
	ip := e.ip
	if ip == nil {
		ip = s.Local
	}
	ip4 := ip.To4()
	if ip4 == nil {
		// 227 умеет описывать только IPv4; для IPv6 нужен EPSV (rfc 2428).
		return Decision{
			Reply: Reply{
				Code:     FTPCodeCommandNotImplemented,
				Messages: []string{"Passive mode without an IPv4 address requires EPSV"},
			},
		}
	}

	// Сокет поднимается до ответа: 227 уходит только когда слушать реально есть
	// где, иначе клиент пойдёт подключаться в никуда.
	ln, err := e.listenPassive()
	if err != nil {
		return Decision{
			Reply: ReplyByCode(FTPCodeDataConnectionUnavailable),
		}
	}

	_, port, err := passiveAddr(ln)
	if err != nil {
		_ = ln.Close()
		return Decision{
			Reply: ReplyByCode(FTPCodeDataConnectionUnavailable),
		}
	}

	s.Data = &DataEndpoint{
		Mode: DataPassive,
		Ip:   ip,
		Port: port,
	}
	s.setListener(ln)

	return Decision{
		Reply: Reply{
			Code: FTPCodePassiveMode,
			Messages: []string{fmt.Sprintf("Entering Passive Mode (%d,%d,%d,%d,%d,%d).",
				ip4[0], ip4[1], ip4[2], ip4[3], port>>8, port&0xff)},
		},
	}
}

// handleABOR — команда, ради которой управляющий поток читается во время передачи
// (§4.1.2). Случая два. Передача идёт: прерывается закрытием канала, а команда молчит
// — сервер обязан отдать «426» и следом «226», и оба ответа пишет поток копии, когда
// io.Copy выйдет по закрытому сокету. Передачи нет: снимается подготовленный
// PORT/PASV, и ABOR подтверждается сразу тем же 226.
func (e *defEngine) handleABOR(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	if e.AbortTransfer(s) {
		return Decision{}
	}

	return Decision{
		Reply: ReplyByCode(FTPCodeDataConnectionClosed),
	}
}
