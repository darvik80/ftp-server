package engine

import "context"

// handleRETR отдаёт файл по каналу данных (§4.1.1). Каталог отвергается до
// открытия: у него нет длины и нет смысла в RETR, для содержимого есть LIST.
func (e *defEngine) handleRETR(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	target := s.resolve(args[0])
	real := s.realPath(target)

	info, err := e.fs.Stat(ctx, real)
	if err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": no such file"),
		}
	}
	if info.IsDir {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": is a directory, use LIST"),
		}
	}

	f, err := e.fs.OpenRead(ctx, real)
	if err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": file unavailable"),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileStatusOk, "Opening "+e.modeName(s)+" mode data connection for "+target),
		Transfer: &Transfer{
			Kind:   TransferRetr,
			Path:   target,
			Source: e.source(s, f),
		},
	}
}

// handleSTOR записывает файл поверх существующего, handleAPPE дописывает.
// Разница только в флаге открытия, поэтому тело общее: две копии однажды
// разошлись бы по кодам и по проверкам.
func (e *defEngine) handleSTOR(ctx context.Context, s *Session, args []string) Decision {
	return e.store(ctx, s, args, TransferStor)
}

func (e *defEngine) handleAPPE(ctx context.Context, s *Session, args []string) Decision {
	return e.store(ctx, s, args, TransferAppe)
}

func (e *defEngine) store(ctx context.Context, s *Session, args []string, kind TransferKind) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	if !s.CanWrite {
		// 550, а не 532: 532 зовёт ACCT (§4.2.2), а здесь прав на запись нет, и
		// учётная запись ни при чём.
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, "permission denied"),
		}
	}

	target := s.resolve(args[0])
	real := s.realPath(target)

	// Канал проверяется до открытия файла: truncate происходит на раскрытии
	// дескриптора, и без PORT/PASV команда стёрла бы содержимое, ответив 503.
	if s.Data == nil {
		return Decision{
			Reply: ReplyByCode(FTPCodeIncorrectSequenceOfCommands),
		}
	}

	// Каталог под именем файла не создаётся и не затирается: ошибка читается
	// клиенту как «не тот путь», а не как испорченный файл.
	if info, err := e.fs.Stat(ctx, real); err == nil && info.IsDir {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": is a directory"),
		}
	}

	f, err := e.fs.OpenWrite(ctx, real, kind == TransferAppe)
	if err != nil {
		// Сюда приходят и ErrPathOutsideRoot, и отсутствующий родительский
		// каталог, и отказ ОС: §4.2.2 для STOR оставляет 550.
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": file unavailable"),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileStatusOk, "Opening "+e.modeName(s)+" mode data connection for "+target),
		Transfer: &Transfer{
			Kind:        kind,
			Path:        target,
			Destination: e.dest(s, f),
		},
	}
}

// handleDELE удаляет файл (§4.1.2). Каталог не удаляется: для этого есть RMD, и
// он требует пустоты — молча удалить дерево одной строкой пути было бы худшим
// из возможных ответов на опечатку в имени.
func (e *defEngine) handleDELE(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}
	if !s.CanWrite {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, "permission denied"),
		}
	}

	target := s.resolve(args[0])
	real := s.realPath(target)

	info, err := e.fs.Stat(ctx, real)
	if err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": no such file"),
		}
	}
	if info.IsDir {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": is a directory, use RMD"),
		}
	}

	if err := e.fs.Remove(ctx, real); err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": could not be deleted"),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileActionCompleted, target+" deleted"),
	}
}

// handleRNFR запоминает переименовываемый путь и ждёт RNTO: пара команд, а не
// одна, поэтому 350 («требуется дальнейшее действие»), а не 250 (§4.2.2).
func (e *defEngine) handleRNFR(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}
	if !s.CanWrite {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, "permission denied"),
		}
	}

	target := s.resolve(args[0])
	if _, err := e.fs.Stat(ctx, s.realPath(target)); err != nil {
		s.RenameFrom = ""

		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, target+": no such file or directory"),
		}
	}

	// Вторая RNFR заменяет пару: клиент, передумавший посередине, не обязан
	// сбрасывать состояние специальной командой.
	s.RenameFrom = target

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileActionPending, "File or directory ok, give destination path"),
	}
}

// handleRNTO завершает пару RNFR→RNTO. Без предшествующей RNFR это ошибка
// последовательности (503), а не отсутствие файла: повторять команду бессмысленно,
// пока не указан источник (§4.2.2).
func (e *defEngine) handleRNTO(ctx context.Context, s *Session, args []string) Decision {
	if len(args) != 1 {
		// До списывания пары: команда с битым синтаксисом не начиналась, и
		// клиент может повторить её, не указывая источник заново.
		return Decision{
			Reply: ReplyByCode(FTPCodeSyntaxErrorInParameters),
		}
	}

	from := s.RenameFrom
	// Дальше пара расходуется в любом исходе: оставшийся источник превратил бы
	// следующую команду в переименование неизвестно чего.
	s.RenameFrom = ""

	if from == "" {
		return Decision{
			Reply: ReplyByCode(FTPCodeIncorrectSequenceOfCommands),
		}
	}
	if !s.CanWrite {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, "permission denied"),
		}
	}

	to := s.resolve(args[0])
	if err := e.fs.Rename(ctx, s.realPath(from), s.realPath(to)); err != nil {
		return Decision{
			Reply: ReplyByCodeAndMsg(FTPCodeFileUnavailable, from+" could not be renamed"),
		}
	}

	return Decision{
		Reply: ReplyByCodeAndMsg(FTPCodeFileActionCompleted, quotePath(from)+" renamed to "+quotePath(to)),
	}
}
