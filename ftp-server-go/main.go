package main

import (
	"context"
	"errors"
	"fmt"
	"ftp-server-go/internal/config"
	"ftp-server-go/internal/log"
	"ftp-server-go/internal/service/engine"
	"ftp-server-go/internal/service/engine/account"
	"ftp-server-go/internal/service/engine/filesystem"
	"ftp-server-go/internal/service/server"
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
	s := server.NewServer(logger, cfg, e)

	g.Go(func() error {
		return s.Run(gCtx)
	})

	if err := g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("services stopped with errors", slog.Any("err", err))
		os.Exit(1)
	}

	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
