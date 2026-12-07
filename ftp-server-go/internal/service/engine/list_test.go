package engine

import (
	"io"
	"strings"
	"testing"
	"time"

	"ftp-server-go/internal/service/engine/filesystem"
)

func TestLSMode(t *testing.T) {
	tests := []struct {
		name  string
		entry filesystem.DirEntry
		want  string
	}{
		{"каталог", filesystem.DirEntry{IsDir: true, Mode: 0o755}, "drwxr-xr-x"},
		{"файл", filesystem.DirEntry{Mode: 0o644}, "-rw-r--r--"},
		{"симлинк", filesystem.DirEntry{IsLink: true, Mode: 0o777, Target: "x"}, "lrwxrwxrwx"},
		{"владелец только", filesystem.DirEntry{Mode: 0o600}, "-rw-------"},
		{"только чтение", filesystem.DirEntry{Mode: 0o444}, "-r--r--r--"},
		// Windows не отдаёт битов доступа: нулевая маска иначе рисовала бы
		// «----------», и клиент показывал бы файлы как недоступные.
		{"пустая маска файла", filesystem.DirEntry{Mode: 0}, "-rw-r--r--"},
		{"пустая маска каталога", filesystem.DirEntry{IsDir: true, Mode: 0}, "drwxr-xr-x"},
	}

	for _, tt := range tests {
		if got := lsMode(tt.entry); got != tt.want {
			t.Errorf("%s: lsMode = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestLSSize(t *testing.T) {
	if got := lsSize(filesystem.DirEntry{IsDir: true, Size: 4096}); got != 0 {
		t.Errorf("lsSize(каталог) = %d, want 0: размер блока клиента не интересует", got)
	}
	if got := lsSize(filesystem.DirEntry{Size: 42}); got != 42 {
		t.Errorf("lsSize = %d, want 42", got)
	}
}

func TestLSTime(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		mtime time.Time
		want  string
	}{
		// Без отметки времени — «сейчас», иначе строка LIST ломается по колонкам.
		{"нулевое время", time.Time{}, "Dec  7 12:00"},
		{"вчера", now.Add(-24 * time.Hour), "Dec  6 12:00"},
		{"первое число", time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC), "Dec  1 09:05"},
		{"двенадцатое (без досрочного пробела)", time.Date(2026, 12, 12, 9, 5, 0, 0, time.UTC), "Dec 12 09:05"},
		// Ровно на границе lsBoundary ещё «недавно»: сравнение строгое.
		{"граница", now.Add(-lsBoundary), "Jun  7 12:00"},
		// Час за границей — тот же день, но уже с годом: 183 суток от 7 декабря
		// попадают на 7 июня.
		{"за границей", now.Add(-lsBoundary - time.Hour), "Jun  7 2026"},
		{"далёкое будущее", now.Add(400 * 24 * time.Hour), "Jan 11 2028"},
	}

	for _, tt := range tests {
		if got := lsTime(tt.mtime, now); got != tt.want {
			t.Errorf("%s: lsTime = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestLSName(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"report.txt", "report.txt"},
		{"отчёт юникод", "отчёт юникод"},
		// В LIST нет экранирования: одна управляющая буква сдвигает разбор
		// листинга у клиента, поэтому каждая заменяется на «?».
		{"a\r\nb", "a??b"},
		{"tab\there", "tab?here"},
		{"nul\x00here", "nul?here"},
		{"del\x7fhere", "del?here"},
		{"", ""},
	}

	for _, tt := range tests {
		if got := lsName(tt.in); got != tt.want {
			t.Errorf("lsName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRenderLS(t *testing.T) {
	now := time.Now()

	file := filesystem.DirEntry{Name: "report.txt", Size: 1234, Mode: 0o644, ModTime: now}
	out := renderLS(file)
	if !strings.HasPrefix(out, "-rw-r--r-- 1 ftp ftp 1234 ") {
		t.Errorf("строка файла = %q", out)
	}
	if !strings.HasSuffix(out, " report.txt\r\n") {
		t.Errorf("строка файла не кончается именем и CRLF: %q", out)
	}
	if strings.Count(out, "\r\n") != 1 {
		t.Errorf("в строке листинга %d CRLF, want 1", strings.Count(out, "\r\n"))
	}

	link := filesystem.DirEntry{Name: "latest", IsLink: true, Mode: 0o777, Target: "build-2", Size: 8, ModTime: now}
	out = renderLS(link)
	if !strings.HasPrefix(out, "lrwxrwxrwx ") || !strings.HasSuffix(out, " latest -> build-2\r\n") {
		t.Errorf("симлинк = %q, want стрелка на цель", out)
	}

	// Цель с управляющими символами тоже чистится: «->» разделяется тем же lsName.
	dirty := filesystem.DirEntry{Name: "l", IsLink: true, Mode: 0o777, Target: "a\tb", Size: 3, ModTime: now}
	if !strings.HasSuffix(renderLS(dirty), " l -> a?b\r\n") {
		t.Errorf("цель симлинка не экранирована: %q", renderLS(dirty))
	}
}

// TestFormatListReader держит потоковую отдачу листинга: список не должен
// материализовываться в памяти целиком, поэтому читатель выдаёт по строке.
func TestFormatListReader(t *testing.T) {
	now := time.Now()
	entries := []filesystem.DirEntry{
		{Name: "one", Size: 1, Mode: 0o644, ModTime: now},
		{Name: "two words", IsDir: true, Mode: 0o755, ModTime: now},
		{Name: "three", Size: 7, Mode: 0o600, ModTime: now},
	}

	want := renderLS(entries[0]) + renderLS(entries[1]) + renderLS(entries[2])

	r := formatList(entries)
	defer r.Close()

	// Читаем крошечными кусками: строка длиннее буфера — типичный случай.
	var got strings.Builder
	buf := make([]byte, 3)
	for range 1000 {
		n, err := r.Read(buf)
		got.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if n == 0 {
			t.Fatal("Read вернул 0 байт без ошибки: читатель застрял")
		}
	}
	if got.String() != want {
		t.Errorf("листинг собран не целиком:\n got %q\nwant %q", got.String(), want)
	}

	// Пустой каталог — пустой поток, а не ошибка: «226» после него законен.
	empty := formatList(nil)
	if n, err := empty.Read(buf); n != 0 || err != io.EOF {
		t.Errorf("пустой список: n=%d err=%v, want 0/EOF", n, err)
	}
	_ = empty.Close()
}
