package engine

import "context"

func (e *defEngine) handleLIST(ctx context.Context, s *Session, args []string) Decision {
	return Decision{
		Reply: ReplyByCode(FTPCodeDataConnectionOpen),
		Transfer: &Transfer{
			Kind: TransferList,
			Path: args[0],
		},
	}
}
