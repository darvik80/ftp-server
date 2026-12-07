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
			Reply: ReplyByCode(FTPCodeSyntaxErrorCommandNotRecognized),
		}
	}

	ip, port, err := parsePortArg(args[0])
	if err != nil {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	s.Data = &DataEndpoint{
		Mode: DataActive,
		Ip:   ip,
		Port: port,
	}

	return Decision{
		Reply: ReplyByCode(FTPCodeCommandCompleted),
	}
}

func (e *defEngine) handlePASV(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorCommandNotRecognized),
		}
	}

	ip, port, err := parsePortArg(args[0])
	if err != nil {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	s.Data = &DataEndpoint{
		Mode: DataActive,
		Ip:   ip,
		Port: port,
	}

	return Decision{
		Reply: ReplyByCode(FTPCodeCommandCompleted),
	}
}
