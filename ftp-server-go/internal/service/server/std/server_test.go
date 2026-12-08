package std

import (
	"context"
	"testing"
	"time"
)

// TestAcquire держит ограничитель сессий: освобождение по ctx.Done обязательно,
// иначе остановка процесса зависнет на ждать свободных слотов.
func TestAcquire(t *testing.T) {
	guard := make(chan struct{}, 1)

	if !acquire(t.Context(), guard) {
		t.Fatal("первый слот не взят")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if acquire(ctx, guard) {
		t.Error("второй слот взят при заполненном ограничителе")
	}

	<-guard
	if !acquire(t.Context(), guard) {
		t.Error("слот не освободился")
	}
}
