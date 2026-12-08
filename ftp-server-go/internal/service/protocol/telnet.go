package protocol

import "strings"

// Байты протокола Telnet, которые RFC 854 разрешает в управляющем потоке FTP.
const (
	telnetIAC = 0xFF // Escape: следующая команда начинается здесь.
	telnetSB  = 0xFA // Начало подподряда (subnegotiation).
	telnetSE  = 0xF0 // Конец подподряда.
)

// StripTelnetIAC вырезает телеНет-команды из строки управляющего соединения.
// Делать это обязан транспорт, а не движок: FTP читает NVT ASCII поверх TCP, и
// телеНет-клиент или прокси вправе вставить IAC в ту же строку, что и команду.
// Оставленные байты превращают «USER admin» в неизвестную команду.
//
// Форма команд разная, поэтому разбор посимвольный: IAC IAC — литеральный 0xFF,
// IAC SB … IAC SE — подподряд произвольной длины, IAC WILL/WONT/DO/DONT — три
// байта с номером опции, прочие (NOP, GA, IP, …) — два. Оборванный на конце
// строки IAC отбрасывается: дописывать недостающий байт из следующего кадра
// нельзя, команды FTP границы кадра не пересекают.
func StripTelnetIAC(line string) string {
	// IndexByte, а не ContainsRune: telnetIAC — это байт 0xFF, а rune с таким
	// значением означает «ÿ» и в UTF-8 встречается в другом месте.
	if strings.IndexByte(line, telnetIAC) < 0 {
		return line
	}

	var b strings.Builder
	b.Grow(len(line))

	for i := 0; i < len(line); {
		if line[i] != telnetIAC {
			b.WriteByte(line[i])
			i++

			continue
		}

		switch {
		case i+1 >= len(line):
			i = len(line)
		case line[i+1] == telnetIAC:
			b.WriteByte(telnetIAC)
			i += 2
		case line[i+1] == telnetSB:
			i += 2
			for i+1 < len(line) && !(line[i] == telnetIAC && line[i+1] == telnetSE) {
				i++
			}
			i += 2
		case line[i+1] >= 0xFB && line[i+1] <= 0xFE:
			i += 3
		default:
			i += 2
		}
	}

	return b.String()
}
