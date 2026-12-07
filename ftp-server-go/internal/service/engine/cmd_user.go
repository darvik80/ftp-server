package engine

import (
	"context"
	"errors"
	"ftp-server-go/internal/service/engine/account"
	"path"
	"slices"
	"strings"
)

func (e *defEngine) handleUSER(ctx context.Context, s *Session, args []string) Decision {
	// Отсутствие аргумента — 501, а не 500: команда распознана, ошибка в
	// параметрах (§4.2.2).
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	s.User = args[0]
	s.Auth = AuthNeedPass

	return Decision{
		Reply: ReplyByCode(FTPCodeNameUserAccepted),
	}
}

func (e *defEngine) handlePASS(ctx context.Context, s *Session, args []string) Decision {
	// Проверка по состоянию входа, а не по последней команде: после отказа
	// (530) клиент обязан иметь возможность повторить PASS, не повторяя USER —
	// это обычный поток «неверный пароль, ввести ещё раз» (§4.1.2, §4.2.2).
	if s.Auth != AuthNeedPass {
		return Decision{
			Reply: ReplyByCode(FTPCodeIncorrectSequenceOfCommands),
		}
	}
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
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
	s.Home = normalizeHome(acc.Home)
	s.CanWrite = acc.CanWrite

	// 230, а не 200: таблица §4.2.2 относит удачный вход к «user logged in».
	// 200 на PASS клиенты читают как «команда понята», а не как начало сессии.
	return Decision{
		Reply: ReplyByCode(FTPCodeUserLoggedIn),
	}
}

// normalizeHome приводит дом учётки к относительному пути внутри корня
// filesystem. Ведущий «/» в Clean гасит побег: «../secret» превращается в
// «secret» под корнем, а не над ним. Пустой или корневой дом означает общий
// корень — видимость не сужается.
func normalizeHome(home string) string {
	h := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(home)), "/")
	if h == "." {
		return ""
	}

	return h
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

// handleHELP отвечает 214, а не 200: §4.2.2 отводит под справку собственный код,
// и клиенты (и тесты) различают по нему «команда понята» от «вот список
// команд». Аргумент HELP игнорируется: справочной подсистемы нет.
func (e *defEngine) handleHELP(ctx context.Context, s *Session, args []string) Decision {
	names := make([]string, 0, len(e.cmd)+len(e.authCmd))
	for name := range e.cmd {
		names = append(names, name)
	}
	for name := range e.authCmd {
		names = append(names, name)
	}
	slices.Sort(names)

	return Decision{
		Reply: Reply{Code: FTPCodeHelpMessage, Messages: []string{
			"Supported commands: " + strings.Join(names, " "),
		}},
	}
}
