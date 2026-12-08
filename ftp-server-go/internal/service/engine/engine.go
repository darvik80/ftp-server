package engine

import (
	"context"
	"io"
)

type DataChannel interface {
	io.ReadWriteCloser
}

type Engine interface {
	RegisterCommands()
	OpenSession(local, remote string) *Session
	Greet(s *Session) Reply
	// Exec исполняет одну строку. Ответ передачи (Decision.Transfer) требует
	// продолжения: RunTransfer, CompleteTransfer и, когда итоговые байты ушли
	// клиенту, Transfer.End.
	Exec(ctx context.Context, s *Session, line string) Decision
	RunTransfer(ctx context.Context, s *Session, t *Transfer) TransferResult
	// CompleteTransfer отдаёт итог передачи списком: прерванная по ABOR копия
	// закрывается парой 426 + 226 (RFC 959 §4.1.2), и один Reply её не описывает.
	CompleteTransfer(ctx context.Context, s *Session, result TransferResult) []Reply
	// AbortTransfer прерывает активную передачу при разрыве соединения; true —
	// перенос был, и итог отдаст goroutine копии.
	AbortTransfer(s *Session) bool
	CloseSession(s *Session, reason CloseReason) Reply
}
