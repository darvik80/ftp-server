package engine

import (
	"context"
	"io"
	"sync"
)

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

	sess *Session        // сессия, чей слот занят передачей
	slot *activeTransfer // само состояние переноса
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

// release закрывает слот активной передачи. Вызывается с того же потока, который
// владеет Transfer, поэтому поле slot правится без блокировки.
func (t *Transfer) release() {
	if t == nil || t.slot == nil {
		return
	}
	t.slot.finish()
	t.sess.endTransfer(t.slot)
	t.slot = nil
}

// Discard выбрасывает передачу, которая не дошла до RunTransfer: транспорт, не
// сумевший отдать 150, обязан закрыть файлы, иначе дескриптор останется висеть.
// Слот освобождается здесь же: копии не будет, а следующая команда ждала бы её
// вечно.
func (t *Transfer) Discard() {
	t.closeFiles()
	t.release()
}

// End говорит движку, что итоговый ответ передачи отдан клиенту. До него
// следующая команда не исполняется: по RFC 959 §4.1.2 закрытие канала и финальный
// ответ (226/426) предшествуют любому другому ответу, поэтому и очередь на вход
// разбирается только после них.
func (t *Transfer) End() { t.release() }

// activeTransfer — состояние переноса, который идёт прямо сейчас. Нужен ABOR:
// команда приходит в поток команд, тогда как копия занята каналом данных, поэтому
// сигнал не может жить в стеке RunTransfer.
//
// Прерывание — это закрытие сокета, а не флаг: io.Copy выходит по ошибке чтения
// или записи, и только так он останавливается посередине большого файла.
type activeTransfer struct {
	mu       sync.Mutex
	dc       io.Closer     // канал данных; до openData его ещё нет
	aborted  bool          // ABOR просил остановиться
	done     chan struct{} // закрыт, когда передача отдала всё, что должна
	finished bool          // done уже закрыт: Discard и End взаимозаменяемы по эффекту
}

// abort гасит канал данных. Если сокета ещё нет, флаг всё равно ставится:
// attach закроет канал, как только тот появится.
func (a *activeTransfer) abort() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.aborted = true
	if a.dc != nil {
		_ = a.dc.Close()
	}
}

// attach регистрирует сокет канала. Если ABOR успел прийти раньше (поток команд
// читается параллельно копии), канал закрывается сразу же: гнать байты в мёртвый
// сокет незачем, и io.Copy вернёт ошибку — то есть 426, которого клиент ждёт.
func (a *activeTransfer) attach(dc io.Closer) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.aborted {
		_ = dc.Close()
	}
	a.dc = dc
}

// wasAborted — просил ли клиент остановить эту передачу. По ответу движок
// различает §4.1.2: обрыв самим соединением даёт одно 426, а прерванная по команде
// передача — 426 и следом подтверждение 226.
func (a *activeTransfer) wasAborted() bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.aborted
}

// finish отмечает перенос завершённым. Повторный вызов безопасен: транспорт, не
// дописавший ответ, всё равно обязан отпустить следующую команду.
func (a *activeTransfer) finish() {
	a.mu.Lock()
	defer a.mu.Unlock()

	if !a.finished {
		a.finished = true
		close(a.done)
	}
}

// wait ждёт конца передачи. Отмена контекста выходит из ожидания: соединение всё
// равно разбирается, а висящая копия его не задержит.
func (a *activeTransfer) wait(ctx context.Context) error {
	select {
	case <-a.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
