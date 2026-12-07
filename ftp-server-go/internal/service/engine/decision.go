package engine

import "io"

type Decision struct {
	Reply    Reply
	Close    bool // QUIT и ответы класса 421
	Transfer *Transfer
}

type TransferKind int

const (
	TransferRetr TransferKind = iota
	TransferStor
	TransferAppe
	TransferList
	TransferNlst
)

type Transfer struct {
	Kind TransferKind
	Path string // цель передачи; в журнал её кладёт RunTransfer при ошибке

	Source      io.ReadCloser
	Destination io.WriteCloser
}

// closeFiles закрывает открытые под передачу файлы. Нужен и после удачной
// передачи, и тогда, когда канал не понадобился: иначе передача оставит
// дескрипторы на ошибочной последовательности команд.
func (t *Transfer) closeFiles() {
	if t.Source != nil {
		_ = t.Source.Close()
	}
	if t.Destination != nil {
		_ = t.Destination.Close()
	}
}
