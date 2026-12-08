package gnet

import (
	"fmt"
	"log/slog"
)

// logBridge — мост между logging.Logger gnet и slog процесса. Без него
// библиотека заводит собственный zap-логгер со своим форматом и файлом, а
// журнал сервера начинает жить в двух местах.
type logBridge struct {
	log *slog.Logger
}

func (b *logBridge) Debugf(format string, args ...any) {
	b.log.Debug(fmt.Sprintf(format, args...))
}

func (b *logBridge) Infof(format string, args ...any) {
	b.log.Info(fmt.Sprintf(format, args...))
}

func (b *logBridge) Warnf(format string, args ...any) {
	b.log.Warn(fmt.Sprintf(format, args...))
}

func (b *logBridge) Errorf(format string, args ...any) {
	b.log.Error(fmt.Sprintf(format, args...))
}

// Fatalf в gnet означает «записать и os.Exit(1)». Здесь вместо выхода — паника:
// процесс всё равно заканчивается, но stack trace и отложенные закрытия виднее,
// чем тихий exit.
func (b *logBridge) Fatalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	b.log.Error(msg)

	panic("gnet: " + msg)
}
