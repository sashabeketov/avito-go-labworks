package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"google.golang.org/grpc"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/container"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
)

func main() {
	os.Exit(exitCode())
}

func exitCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		telemetry.NewLogger("error").ErrorContext(ctx, "trip service stopped", "error", err)
		return 1
	}

	return 0
}

func run(ctx context.Context) error {
	cfg, err := config.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	var listen net.ListenConfig
	httpListener, err := listen.Listen(ctx, "tcp", cfg.HTTP.Addr)
	if err != nil {
		return fmt.Errorf("listen for HTTP: %w", err)
	}
	defer func() { _ = httpListener.Close() }()
	grpcListener, err := listen.Listen(ctx, "tcp", cfg.GRPC.Addr)
	if err != nil {
		return fmt.Errorf("listen for gRPC: %w", err)
	}
	defer func() { _ = grpcListener.Close() }()

	app, err := container.New(ctx, cfg)
	if err != nil {
		return fmt.Errorf("build application: %w", err)
	}
	server := &http.Server{
		Addr:              cfg.HTTP.Addr,
		Handler:           app.Handler,
		ReadTimeout:       cfg.HTTP.ReadTimeout,
		ReadHeaderTimeout: cfg.HTTP.ReadHeaderTimeout,
		WriteTimeout:      cfg.HTTP.WriteTimeout,
		IdleTimeout:       cfg.HTTP.IdleTimeout,
	}

	app.Logger.InfoContext(ctx, "service starting", "http.addr", httpListener.Addr(), "grpc.addr", grpcListener.Addr())
	serveErr := make(chan error, 2)
	go func() {
		err := server.Serve(httpListener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		if err != nil {
			err = fmt.Errorf("HTTP server: %w", err)
		}
		serveErr <- err
	}()
	go func() {
		err := app.GRPC.Serve(grpcListener)
		if errors.Is(err, grpc.ErrServerStopped) {
			err = nil
		}
		if err != nil {
			err = fmt.Errorf("gRPC server: %w", err)
		}
		serveErr <- err
	}()

	var listenErr error
	remaining := cap(serveErr)
	select {
	case listenErr = <-serveErr:
		remaining--
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.App.ShutdownTimeout)
	defer cancel()

	shutdownErr := shutdownWithin(shutdownCtx, func() error {
		return shutdown(shutdownCtx, app, server, serveErr, remaining)
	})
	err = errors.Join(listenErr, shutdownErr)
	if err == nil {
		app.Logger.InfoContext(shutdownCtx, "service stopped")
	}
	return err
}

func shutdownWithin(ctx context.Context, stop func() error) error {
	done := make(chan error, 1)
	go func() { done <- stop() }()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// main exits even if a dependency is still stuck closing.
		return fmt.Errorf("service exceeded SHUTDOWN_TIMEOUT: %w", ctx.Err())
	}
}

func shutdown(ctx context.Context, app *container.App, server *http.Server, serveErr <-chan error, remaining int) error {
	app.StopServingGRPC()
	grpcStopped := make(chan error, 1)
	go func() { grpcStopped <- shutdownGRPC(ctx, app.GRPC) }()

	var shutdownErr error
	if err := server.Shutdown(ctx); err != nil {
		shutdownErr = errors.Join(fmt.Errorf("shutdown HTTP server: %w", err), server.Close())
	}
	shutdownErr = errors.Join(shutdownErr, <-grpcStopped)
	for range remaining {
		shutdownErr = errors.Join(shutdownErr, <-serveErr)
	}
	return errors.Join(shutdownErr, app.Close(ctx))
}

func shutdownGRPC(ctx context.Context, server *grpc.Server) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.GracefulStop()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		server.Stop()
		return fmt.Errorf("shutdown gRPC server: %w", ctx.Err())
	}
}
