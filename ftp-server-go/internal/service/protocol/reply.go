// Package protocol — часть разговора FTP, не зависящая от транспорта: как
// ответ упаковывается в байты (RFC 959 §4.2) и как из строки команды снимаются
// телеНет-команды (RFC 959 §5.2, RFC 854).
//
// Оба управляющих транспорта — stdlib и gnet — вызывают этот код из одного
// места. Формат ответа и правила разбора потока относятся к протоколу, а не к
// способу читать сокет, поэтому между реализациями они расходятся не могут.
package protocol

import (
	"io"
	"strconv"
	"strings"

	"ftp-server-go/internal/service/engine"
)

// MaxCommandBytes — предел длины строки команды. Переполнение означает, что
// клиент либо прислал мусор, либо пытается удержать сервер на неограниченном
// буфере; ответ — 501 и закрытие соединения.
const MaxCommandBytes = 2048

// WriteReply форматирует ответ и записывает его в w.
func WriteReply(w io.Writer, reply engine.Reply) error {
	_, err := w.Write(FormatReply(reply))
	return err
}

// FormatReply собирает ответ в байты. Транспорт, который не может писать в
// сокет из своей goroutine (gnet), получает готовый буфер и отдаёт его
// Conn.AsyncWrite.
func FormatReply(reply engine.Reply) []byte {
	// Нулевой код — это не ответ, а молчание: ABOR, заставший передачу в работе,
	// не пишет в управляющий поток, пока копия не отдала свои 426 и 226 (§4.1.2).
	// Без проверки на проводе появилась бы строка «0 …», которой в таблице кодов нет.
	if reply.Code == 0 {
		return nil
	}

	var builder strings.Builder
	code := strconv.Itoa(int(reply.Code))

	lines := reply.Messages
	if len(lines) == 0 {
		lines = []string{engine.MsgByCode(reply.Code)}
	}

	// Многострочность определяется не только Body: RFC 959 §4.2 требует, чтобы
	// каждое продолжение начиналось с кода и дефиса. Иначе первой строки нет
	// вовсе, и клиент не видит начала ответа.
	multi := len(lines) > 1 || len(reply.Body) > 0

	for _, line := range lines {
		builder.WriteString(code)
		if multi {
			builder.WriteString("-")
		} else {
			builder.WriteString(" ")
		}
		builder.WriteString(line)
		builder.WriteString("\r\n")
	}

	for _, b := range reply.Body {
		// Строки данных FEAT и HELP — ровно с одним ведущим пробелом.
		builder.WriteString(" ")
		builder.WriteString(b)
		builder.WriteString("\r\n")
	}

	// Терминатор «<code> End» нужен только многострочному ответу, и принадлежит
	// он, а не ответу целиком: каждая строка уже оканчивается на <CRLF> (§4.2),
	// иначе однозначное сообщение получает пустую строку хвостом, и клиент,
	// читающий ответы построчно, принимает её за начало следующего.
	if multi {
		builder.WriteString(code)
		builder.WriteString(" End\r\n")
	}

	return []byte(builder.String())
}

// FormatReplies склеивает группу ответов в один буфер. Порядок списка — порядок на
// проводе: пару «426 … 226» из §4.1.2 клиент обязан увидеть именно в ней, и одной
// записью, чтобы другой пишущий не вставил между строками свой ответ.
func FormatReplies(replies []engine.Reply) []byte {
	var out []byte
	for _, r := range replies {
		out = append(out, FormatReply(r)...)
	}

	return out
}
