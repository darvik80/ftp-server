package main

import (
	"context"
	"errors"
	"fmt"
	"ftp-server-go/internal/config"
	"ftp-server-go/internal/log"
	"ftp-server-go/internal/service"
	"ftp-server-go/internal/service/engine"
	"ftp-server-go/internal/service/engine/account"
	"ftp-server-go/internal/service/engine/filesystem"
	"ftp-server-go/internal/service/server/gnet"
	"ftp-server-go/internal/service/server/std"
	"ftp-server-go/internal/store"
	"ftp-server-go/internal/store/repository"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sync/errgroup"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func run(ctx context.Context) error {
	cfg, err := config.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger, closeLog, err := log.Setup(cfg.Logger)
	if err != nil {
		return fmt.Errorf("setup logger: %w", err)
	}
	defer func() { _ = closeLog() }()

	ctx = log.WithLogger(ctx, logger)

	logger.Info("starting server", "version", version, "commit", commit, "date", date)
	g, gCtx := errgroup.WithContext(ctx)

	db, err := store.Open(ctx, cfg)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}

	accRepo := repository.NewAccountRepository(db)
	if err := repository.AutoMigrate(ctx, db); err != nil {
		return fmt.Errorf("auto migrate: %w", err)
	}
	acc := account.New(accRepo)
	for _, a := range cfg.Accounts.Users {
		// Учётка уже существует — home из конфига не применяется: источник
		// истины для существующих записей база данных, иначе правка конфига
		// молча перематывала бы дома при каждом запуске.
		if err := acc.Register(ctx, a.Username, a.Password, a.Home); err != nil && !errors.Is(err, account.ErrUserAlreadyExists) {
			return fmt.Errorf("create account: %w", err)
		}
	}

	fs, err := filesystem.New(cfg)
	if err != nil {
		return fmt.Errorf("setup filesystem: %w", err)
	}

	e := engine.NewDefaultEngine(cfg, acc, fs)
	e.RegisterCommands()
	s, err := newTransport(logger, cfg, e)
	if err != nil {
		return fmt.Errorf("transport: %w", err)
	}

	g.Go(func() error {
		return s.Run(gCtx)
	})

	if err := g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("services stopped with errors", slog.Any("err", err))
		os.Exit(1)
	}

	return nil
}

// newTransport выбирает, как слушать управляющее соединение. Протокол целиком
// живёт в engine, поэтому ветвление касается только сокетов: обе реализации
// дают одинаковые ответы RFC 959 и расходятся лишь в способе читать строки.
func newTransport(logger *slog.Logger, cfg *config.Config, e engine.Engine) (service.Service, error) {
	name := cfg.Server.Transport
	if name == "" {
		name = config.TransportStd
	}

	switch name {
	case config.TransportStd:
		return std.NewServer(logger, cfg, e), nil
	case config.TransportGnet:
		return gnet.NewServer(logger, cfg, e), nil
	default:
		return nil, fmt.Errorf("unknown transport %q: want %q or %q",
			name, config.TransportStd, config.TransportGnet)
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
