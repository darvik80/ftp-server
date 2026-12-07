package engine

import (
	"context"
	"errors"
	"ftp-server-go/internal/service/engine/account"
)

func (e *defEngine) handleUSER(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorCommandNotRecognized),
		}
	}

	s.User = args[0]
	s.Auth = AuthNeedPass

	return Decision{
		Reply: ReplyByCode(FTPCodeNameUserAccepted),
	}
}

func (e *defEngine) handlePASS(ctx context.Context, s *Session, args []string) Decision {
	if s.LastCommand != "USER" {
		return Decision{
			Reply: ReplyByCode(FTPCodeIncorrectSequenceOfCommands),
		}
	}
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorCommandNotRecognized),
		}
	}

	acc, err := e.acc.Authenticate(ctx, s.User, args[0])
	switch {
	case errors.Is(err, account.ErrAuthFailed) || errors.Is(err, account.ErrUserNotFound):
		return Decision{
			Reply: ReplyByCode(FTPCodeLoginIncorrect),
		}
	case err != nil:
		return Decision{
			Reply: ReplyByCode(FTPCodeServiceUnavailable),
		}
	default:
	}

	s.Auth = AuthOK
	// Снимок учётки на время разговора (см. docs/architecture.md): Home задаёт
	// границу внутри корня filesystem, CanWrite понадобится первым командам
	// записи. Перечитывать строку пользователя при каждой команде не надо.
	s.Home = acc.Home
	s.CanWrite = acc.CanWrite

	return Decision{
		Reply: ReplyByCode(FTPCodeCommandCompleted),
	}
}

// handleQUIT закрывает управляющее соединение по инициативе клиента: 221 и флаг
// Close, чтобы транспорт остановил цикл (§4.1.2, таблица §4.2.2 — 221/500).
// Вход не требуется: QUIT законен в любом состоянии.
func (e *defEngine) handleQUIT(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	return Decision{
		Reply: ReplyByCode(FTPCodeServiceClosing),
		Close: true,
	}
}

// handleNOOP ничего не меняет и отвечает 200 в любом состоянии (§4.1.2). Им
// клиент держит живым соединение через таймауты промежуточных устройств.
func (e *defEngine) handleNOOP(ctx context.Context, s *Session, args []string) Decision {
	return Decision{
		Reply: ReplyByCode(FTPCodeCommandCompleted),
	}
}

func (e *defEngine) handleHELP(ctx context.Context, s *Session, args []string) Decision {
	return Decision{
		Reply: Reply{Code: FTPCodeCommandCompleted, Messages: []string{
			"HELP command",
		}},
	}
}
