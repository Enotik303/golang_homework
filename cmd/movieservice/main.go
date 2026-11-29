package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"movieservice/gen/moviepb"
	"movieservice/internal/adapter/moviestand"
	"movieservice/internal/adapter/postgres"
	"movieservice/internal/adapter/searchstore"
	"movieservice/internal/handler/grpchandler"
	"movieservice/internal/handler/httphandler"
	"movieservice/internal/usecase"
	"movieservice/migrations"
)

func main() {
	if err := run(); err != nil {
		slog.Error("сервис завершился с ошибкой", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	repo, err := postgres.NewRepository(ctx, cfg.databaseURL)
	if err != nil {
		return err
	}
	defer repo.Close()

	if err := repo.Migrate(migrations.FS); err != nil {
		return err
	}
	slog.Info("миграции применены")

	store, err := searchstore.New(ctx, cfg.redisAddr)
	if err != nil {
		return err
	}
	defer store.Close()

	provider := moviestand.NewClient(cfg.movieBaseURL, cfg.requestTimeout)
	uc := usecase.NewService(provider, repo, store, store, cfg.workers)

	if err := uc.SyncMovies(ctx); err != nil {
		return err
	}

	if err := uc.RebuildSearchIndex(ctx); err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:              cfg.httpAddr,
		Handler:           httphandler.NewRouter(uc),
		ReadHeaderTimeout: 5 * time.Second,
	}

	lis, err := net.Listen("tcp", cfg.grpcAddr)
	if err != nil {
		return err
	}
	grpcSrv := grpc.NewServer()
	moviepb.RegisterMovieServiceServer(grpcSrv, grpchandler.NewServer(uc))

	errCh := make(chan error, 2)
	go func() {
		slog.Info("HTTP-сервер запущен", "addr", cfg.httpAddr)
		if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		slog.Info("gRPC-сервер запущен", "addr", cfg.grpcAddr)
		if err := grpcSrv.Serve(lis); err != nil {
			errCh <- err
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
		slog.Info("получен сигнал, останавливаем сервис")
	case runErr = <-errCh:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_ = httpSrv.Shutdown(shutdownCtx)

	stopped := make(chan struct{})
	go func() {
		grpcSrv.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-shutdownCtx.Done():
		grpcSrv.Stop()
	}
	return runErr
}
