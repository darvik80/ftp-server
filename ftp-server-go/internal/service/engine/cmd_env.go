package engine

import (
	"context"
	"strings"
)

// handleSYST отдаёт 215 и имя системы из Assigned Numbers (RFC 959 §4.1.2,
// §4.2.2). Тип важен клиентам: по нему выбирают, как разбирать LIST, а LIST у нас
// отрисован в unix-формате — значит «UNIX Type: L8».
func (e *defEngine) handleSYST(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeSystemType, "UNIX Type: L8"),
	}
}

// handleFEAT перечисляет расширения (RFC 2389 §3.2). В списке только реально
// поддержанное: OPTS реализован, но перечислять его не надо, а MLST, SIZE и
// прочие ещё нет.
func (e *defEngine) handleFEAT(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 0 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsgAndBody(FTPCodeSystemStatus, "Extensions supported", []string{"UTF8"}),
	}
}

// handleTYPE задаёт тип представления данных (RFC 959 §4.1.2). Минимум по §5.1 —
// «ASCII без управления печатью»; IMAGE добавлен, потому что без него бинарные
// файлы передаются испорченными. Остальные параметры означают конвертацию на
// канале данных, которой нет, поэтому 504, а не 501: синтаксис правилен, не
// реализован параметр.
func (e *defEngine) handleTYPE(ctx context.Context, s *Session, args []string) Decision {
	// Аргумент приходит одной строкой (см. parseCommand), поля извлекает сам
	// TYPE: «TYPE  I» с двойным пробелом по §4.1.2 законен и не должен выглядеть
	// как неизвестный тип.
	w := words(args)
	if len(w) == 0 || len(w) > 2 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	// Символы параметров регистронезависимы: §2.2 прямо приводит «A или a для
	// TYPE ASCII».
	typ := strings.ToUpper(w[0])
	format := ""
	if len(w) == 2 {
		format = strings.ToUpper(w[1])
	}

	switch typ {
	case "A":
		// N — «не для печати», тот же ASCII, что и TYPE A без параметра. T и C
		// (управление кареткой), как и 7/8 из §3.1, требуют работы с байтами
		// передачи.
		if format != "" && format != "N" {
			return Decision{
				Reply: ReplyByCodeAndMsg(FTPCodeCommandNotImplementedForParameter, "Only TYPE A without format and TYPE I are supported"),
			}
		}
	case "I":
		if format != "" {
			return Decision{
				Reply: ReplyByCodeAndMsg(FTPCodeSyntaxErrorInParameters, "TYPE I takes no parameter"),
			}
		}
	default:
		// E, L <byte-size>, неизвестные буквы.
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeCommandNotImplementedForParameter, "Unrecognized TYPE"),
		}
	}

	// Format в состояние не кладётся: T и C отвергаются, так что правило §4.1.2
	// «изменить только первый аргумент — значит вернуть Format к N» выполняется
	// само. Появится поддержка каретки — придётся сбрасывать явно.
	s.Repr.Type = typ[0]

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeCommandCompleted, "Type set to "+typ),
	}
}

// handleMODE выбирает режим передачи. Потоковый — обязательный минимум §5.1;
// block и compressed меняют рамку данных, которую никто не строит, поэтому 504.
func (e *defEngine) handleMODE(ctx context.Context, s *Session, args []string) Decision {
	w := words(args)
	if len(w) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	mode := strings.ToUpper(w[0])
	if mode != "S" {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeCommandNotImplementedForParameter, "Only stream mode is supported"),
		}
	}

	s.Repr.Mode = mode[0]

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeCommandCompleted, "Mode set to S"),
	}
}

// handleSTRU задаёт структуру файла. «Файл» — значение по умолчанию и единственная
// реализованная структура: R требует записей с границами, P — страниц (§3.3).
func (e *defEngine) handleSTRU(ctx context.Context, s *Session, args []string) Decision {
	w := words(args)
	if len(w) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	stru := strings.ToUpper(w[0])
	if stru != "F" {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeCommandNotImplementedForParameter, "Only file structure is supported"),
		}
	}

	s.Repr.Stru = stru[0]

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeCommandCompleted, "Structure set to F"),
	}
}

// handleOPTS выбирает поведение целевой команды (RFC 2389 §4). OPTS обязателен
// там же, где FEAT, и не перечисляется в её ответе. Фичей с опциями одна: UTF8.
// Сервер всегда в UTF-8 — пути Go это UTF-8, конвертации в локальную кодировку
// нет — поэтому ON принимается без изменения состояния, а OFF дать нечем: это
// постоянная ошибка, значит 501, а не 451. 200 на OFF был бы ложью: клиент
// перешёл бы на свою кодировку и получил бы мусор в именах.
func (e *defEngine) handleOPTS(ctx context.Context, s *Session, args []string) Decision {
	w := words(args)
	if len(w) != 2 {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeSyntaxErrorInParameters, "Syntax: OPTS <feature> <option>"),
		}
	}

	// Имена фич и опций регистронезависимы (ABNF-строки), parseCommand не
	// нормализует регистр аргументов.
	feature, option := strings.ToUpper(w[0]), strings.ToUpper(w[1])

	switch feature {
	case "UTF8":
		if option == "ON" {
			return Decision{
				Reply: ReplyByCodeAndMsg(FTPCodeCommandCompleted, "Always in UTF8 mode"),
			}
		}
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeSyntaxErrorInParameters, "UTF8 is always on"),
		}

	default:
		// OPTS FEAT и OPTS OPTS не существует; SIZE и прочие команды опций не
		// имеют. opts-bad для распознанной цели без опций — тоже 501.
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeSyntaxErrorInParameters, "No options for that command"),
		}
	}
}
