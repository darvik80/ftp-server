// Package gnet — транспорт управляющего соединения поверх
// github.com/panjf2000/gnet/v2. Библиотека импортируется под алиасом: имя
// пакета с ней совпадает.
//
// Разделение ответственности то же, что у std: протокол знает engine, пакет
// знает только про сокеты. Отличия диктует модель gnet — соединение принадлежит
// событийному циклу, и блокировка в callback останавливает всех клиентов этого
// цикла:
//
//   - OnTraffic только вытаскивает готовые строки и складывает их в очередь
//     соединения; разбор команды, обращения к базе и копирование канала данных
//     делает отдельная goroutine соединения;
//   - ответы пишет владелец соединения, поэтому воркер не пишет в сокет сам, а
//     кладёт байты в исходящую очередь и будит цикл через Conn.Wake;
//   - канал данных остаётся на стандартной библиотеке: движок событий принимает
//     адреса заранее, а порт PASV известен только после LISTEN;
//   - простоя по Conn.SetReadDeadline нет (ErrUnsupportedOp), таймаут считает
//     сам воркер по времени последней активности.
package gnet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	gnetlib "github.com/panjf2000/gnet/v2"
	errorx "github.com/panjf2000/gnet/v2/pkg/errors"

	"ftp-server-go/internal/config"
	"ftp-server-go/internal/service"
	"ftp-server-go/internal/service/engine"
)

// maxQueuedCommands — предел неподранных команд одного соединения. OnTraffic
// обязан вычитать вход до конца (иначе при edge-triggered вводе данных могут
// остаться уже прочитанные, но не обработанные байты), значит переполнение
// возможно только когда клиент шлёт команды быстрее, чем воркер успевает
// отвечать. Копить это в памяти смысла нет: соединение закрывается.
const maxQueuedCommands = 64

// stopGrace — сколько даём движку gnet долить ответы и закрыть соединения после
// того, как воркеры разослали 421.
const stopGrace = 5 * time.Second

type server struct {
	// Пустые реализации OnTick и остальных: переопределены только нужные
	// события.
	gnetlib.BuiltinEventEngine

	cfg    *config.ServerConfig
	engine engine.Engine
	logS   *slog.Logger
	logC   *slog.Logger

	// ctx запуска: нужен воркеру соединения, чтобы Engine.Exec получал отмену
	// процесса, а не отдельный контекст транспорта.
	ctx context.Context

	// slotted: слот под сессию занят. Ограничитель тот же, что у std: воркер
	// ждёт освобождения, а не отказывает клиенту, — иначе два транспорта
	// вели бы себя по-разному при заполненном max_sessions.
	slots chan struct{}

	// stop закрывается перед остановкой движка: воркеры успевают отправить 421
	// и попросить закрыть соединение, пока событийные циклы ещё живы.
	stop     chan struct{}
	stopOnce sync.Once

	// booted передаёт handle движка из OnBoot: без него Engine.Stop не вызвать,
	// и гонка «контекст отменён до готовности движка» читается из канала, а не
	// из общего поля.
	booted chan gnetlib.Engine

	live atomic.Int64
}

func NewServer(log *slog.Logger, cfg *config.Config, e engine.Engine) service.Service {
	return &server{
		cfg:    &cfg.Server,
		engine: e,
		// Имя целиком: консольный вывод обрезает колонку логами до десяти
		// знаков, и «ftp-server-gnet» печатался бы как «ftp-server».
		logS:   log.With("logger", "ftp-gnet"),
		logC:   log.With("logger", "gnet-conn"),
		slots:  make(chan struct{}, cfg.Server.MaxSessions),
		stop:   make(chan struct{}),
		booted: make(chan gnetlib.Engine, 1),
	}
}

func (s *server) Name() string {
	return "ftp-server-gnet"
}

func (s *server) Run(ctx context.Context) error {
	// Записано до запуска gnet: goroutine OnOpen читают уже после, и порядок
	// задаётся созданием движка, а не гонкой.
	s.ctx = ctx

	addr := s.cfg.Address + ":" + strconv.Itoa(s.cfg.Port)
	s.logS.Info("gnet: listening", slog.String("address", s.cfg.Address), slog.Int("port", s.cfg.Port))

	// gnet.Run блокирует до остановки движка и обязан вызываться вне callback,
	// поэтому запуск в отдельной goroutine, а остановка — по каналу ниже.
	runErr := make(chan error, 1)
	go func() {
		runErr <- gnetlib.Run(s, "tcp://"+addr,
			gnetlib.WithLogger(&logBridge{log: s.logS}))
	}()

	var eng gnetlib.Engine
	select {
	case eng = <-s.booted:
	case err := <-runErr:
		// Слушатель не поднялся (порт занят, адрес недоступен) — ошибка
		// запуска, а не тишина.
		return fmt.Errorf("gnet: serve %s: %w", addr, err)
	case <-ctx.Done():
		// Отмена пришла раньше, чем движок сообщил о готовности: слушатель
		// закроет сам gnet, остаётся не оставить воркеров без сигнала.
		s.stopOnce.Do(func() { close(s.stop) })
		return ctx.Err()
	}

	// Основная фаза: ждать отмены процесса или досрочного выхода движка.
	select {
	case <-ctx.Done():
	case err := <-runErr:
		s.stopOnce.Do(func() { close(s.stop) })
		if err != nil && !errors.Is(err, errorx.ErrEngineShutdown) {
			return fmt.Errorf("gnet: run: %w", err)
		}

		return ctx.Err()
	}

	s.logS.Info("gnet: waiting for active connections to complete", slog.Int64("sessions", s.live.Load()))
	s.stopOnce.Do(func() { close(s.stop) })

	// Stop опрашивает состояние в том же контексте, поэтому ему нужен
	// независимый дедлайн: основной контекст уже отменён.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGrace)
	defer cancel()

	// Engine.Stop вызывает shutdown() сразу: соединения рвутся вместе с
	// неотданными ответами, и клиент вместо 421 получает разрыв. Значит
	// прощальные строки надо отправить до остановки движка.
	if !s.waitDrained(stopCtx) {
		s.logS.Warn("gnet: connections still open when stopping engine", slog.Int64("sessions", s.live.Load()))
	}

	if err := eng.Stop(stopCtx); err != nil {
		s.logS.Warn("gnet: engine stopped with pending connections", slog.Any("err", err))
	}

	if err := <-runErr; err != nil {
		return fmt.Errorf("gnet: run: %w", err)
	}

	s.logS.Info("gnet: all connections closed.")

	return ctx.Err()
}

func (s *server) acquire() bool {
	select {
	case s.slots <- struct{}{}:
		return true
	case <-s.stop:
		return false
	}
}

// waitDrained ждёт, пока воркеры разойдутся: каждый из них обязан отправить
// 421 и дождаться, пока событийный цикл закроет соединение.
func (s *server) waitDrained(ctx context.Context) bool {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		if s.live.Load() == 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return s.live.Load() == 0
		case <-ticker.C:
		}
	}
}

func (s *server) stopped() <-chan struct{} {
	return s.stop
}
