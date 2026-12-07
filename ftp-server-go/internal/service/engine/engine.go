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
	Exec(ctx context.Context, s *Session, line string) Decision
	RunTransfer(ctx context.Context, s *Session, t *Transfer) TransferResult
	CompleteTransfer(ctx context.Context, s *Session, result TransferResult) Reply
	CloseSession(s *Session, reason CloseReason) Reply
}
