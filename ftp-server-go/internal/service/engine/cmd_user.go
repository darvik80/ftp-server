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

	_, err := e.acc.Authenticate(ctx, s.User, args[0])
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
