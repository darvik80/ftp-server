package engine

import (
	"slices"
	"testing"
)

func TestExecSYST(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	d := e.Exec(ctx, s, "SYST")
	if d.Reply.Code != FTPCodeSystemType {
		t.Fatalf("SYST code = %d, want 215", d.Reply.Code)
	}
	// «UNIX Type: L8» — обещание формата LIST: клиенты по этому слову выбирают,
	// как разбирать строки каталога.
	if !slices.Equal(d.Reply.Messages, []string{"UNIX Type: L8"}) {
		t.Errorf("SYST messages = %q", d.Reply.Messages)
	}
	if len(d.Reply.Body) != 0 {
		t.Errorf("SYST body = %q, want пусто", d.Reply.Body)
	}
	// Хвостовой пробел не превращает команду без параметров в ошибку аргумента.
	wantCode(t, "SYST ", e.Exec(ctx, s, "SYST "), FTPCodeSystemType)
	wantCode(t, "SYST x", e.Exec(ctx, s, "SYST x"), FTPCodeSyntaxErrorInParameters)
}

func TestExecFEAT(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	d := e.Exec(ctx, s, "FEAT")
	if d.Reply.Code != FTPCodeSystemStatus {
		t.Fatalf("FEAT code = %d, want 211", d.Reply.Code)
	}
	// В списке только реально поддержанное: SIZE без обработчика клиенту
	// обещать нельзя.
	if !slices.Equal(d.Reply.Body, []string{"UTF8"}) {
		t.Errorf("FEAT body = %q, want [UTF8]", d.Reply.Body)
	}
	for _, name := range d.Reply.Body {
		if name == "OPTS" || name == "FEAT" {
			t.Errorf("FEAT перечисляет %q: RFC 2389 §3.2 этого не требует, а клиенты спотыкаются", name)
		}
	}
	wantCode(t, "FEAT x", e.Exec(ctx, s, "FEAT x"), FTPCodeSyntaxErrorInParameters)
}

func TestExecTYPE(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	tests := []struct {
		line string
		want FtpCode
		typ  byte
	}{
		{"TYPE I", FTPCodeCommandCompleted, 'I'},
		{"TYPE A", FTPCodeCommandCompleted, 'A'},
		{"type a", FTPCodeCommandCompleted, 'A'},
		{"TYPE i", FTPCodeCommandCompleted, 'I'},
		// Разделитель полей — один или несколько <SP> (§2.2, §4.1.2).
		{"TYPE  I", FTPCodeCommandCompleted, 'I'},
		{"TYPE A N", FTPCodeCommandCompleted, 'A'},
		{"TYPE   A   N", FTPCodeCommandCompleted, 'A'},
		// Формат с управлением кареткой требует работы с байтами канала.
		{"TYPE A T", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE A C", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE E", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE L 8", FTPCodeCommandNotImplementedForParameter, 'A'},
		{"TYPE X", FTPCodeCommandNotImplementedForParameter, 'A'},
		// Синтаксис правильный, поля лишние; у IMAGE второго поля нет вовсе.
		// Отказ не трогает Repr: тип остаётся тем, что был до команды.
		{"TYPE I X", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE A N T", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE ", FTPCodeSyntaxErrorInParameters, 'A'},
		{"TYPE   ", FTPCodeSyntaxErrorInParameters, 'A'},
	}

	for _, tt := range tests {
		wantCode(t, tt.line, e.Exec(ctx, s, tt.line), tt.want)
		if s.Repr.Type != tt.typ {
			t.Errorf("после %q Repr.Type = %q, want %q", tt.line, s.Repr.Type, tt.typ)
		}
	}
}

func TestExecMODESTRU(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	tests := []struct {
		line string
		want FtpCode
		mode byte
		stru byte
	}{
		{"MODE S", FTPCodeCommandCompleted, 'S', 'F'},
		{"MODE  S", FTPCodeCommandCompleted, 'S', 'F'},
		{"MODE s", FTPCodeCommandCompleted, 'S', 'F'},
		{"MODE B", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"MODE C", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"MODE", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
		// Два поля там, где §5.3.2 задаёт одно.
		{"MODE S S", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
		{"STRU F", FTPCodeCommandCompleted, 'S', 'F'},
		{"STRU  F", FTPCodeCommandCompleted, 'S', 'F'},
		{"STRU R", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"STRU P", FTPCodeCommandNotImplementedForParameter, 'S', 'F'},
		{"STRU", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
		{"STRU F F", FTPCodeSyntaxErrorInParameters, 'S', 'F'},
	}

	for _, tt := range tests {
		wantCode(t, tt.line, e.Exec(ctx, s, tt.line), tt.want)
		if s.Repr.Mode != tt.mode || s.Repr.Stru != tt.stru {
			t.Errorf("после %q Repr = %+v, want mode %q stru %q", tt.line, s.Repr, tt.mode, tt.stru)
		}
	}
}

func TestExecOPTS(t *testing.T) {
	e, _, _ := newTestEngine(t)
	s := newSession(t, e)
	ctx := t.Context()

	d := e.Exec(ctx, s, "OPTS UTF8 ON")
	if d.Reply.Code != FTPCodeCommandCompleted {
		t.Fatalf("OPTS UTF8 ON code = %d, want 200", d.Reply.Code)
	}

	tests := []struct {
		line string
		want FtpCode
	}{
		{"opts utf8 on", FTPCodeCommandCompleted},
		{"OPTS  UTF8  ON", FTPCodeCommandCompleted},
		// OFF дать нечем: сервер всегда в UTF-8. 200 был бы ложью, а opts-bad
		// по RFC 2389 §4 — это 451/501, но не 504.
		{"OPTS UTF8 OFF", FTPCodeSyntaxErrorInParameters},
		{"OPTS UTF8", FTPCodeSyntaxErrorInParameters},
		{"OPTS MLST type;size", FTPCodeSyntaxErrorInParameters},
		{"OPTS", FTPCodeSyntaxErrorInParameters},
		{"OPTS ", FTPCodeSyntaxErrorInParameters},
	}

	for _, tt := range tests {
		wantCode(t, tt.line, e.Exec(ctx, s, tt.line), tt.want)
	}
}
