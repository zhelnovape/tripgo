package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"

	"github.com/zhelnovape/template/internal/config"
	"github.com/zhelnovape/template/internal/container"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("%v", err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	c, err := container.New(ctx, cfg)
	if err != nil {
		return fmt.Errorf("build container: %w", err)
	}

	appCtx, cancelApp := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelApp()
	if err := c.PositionsPoller.Start(appCtx); err != nil {
		return fmt.Errorf("start positions poller: %w", err)
	}

	if err := c.Consumer.Start(appCtx); err != nil {
		return fmt.Errorf("start commands consumer: %w", err)
	}

	serveErr := serve(ctx, c, cfg.GRPC.Addr)

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
	defer cancel()

	if err := shutdown(shutdownCtx, c); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			c.Logger.Error("shutdown timeout exceeded, forcing exit", "timeout", cfg.ShutdownTimeout)
		}
		return errors.Join(serveErr, err)
	}

	c.Logger.Info("service stopped")
	return serveErr
}

func serve(ctx context.Context, c *container.Container, grpcAddr string) error {
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", grpcAddr)
	if err != nil {
		return fmt.Errorf("listen grpc: %w", err)
	}

	srvErr := make(chan error, 2)

	go func() {
		c.Logger.Info("service started", "addr", c.Server.Addr)
		if err := c.Server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			srvErr <- fmt.Errorf("failed to start server: %w", err)
			return
		}
		srvErr <- nil
	}()

	go func() {
		srvErr <- c.GRPCServer.Serve(lis)
	}()

	select {
	case <-ctx.Done():
		c.Logger.Info("shutdown signal received")
		return nil
	case err := <-srvErr:
		return err
	}
}

func shutdown(ctx context.Context, c *container.Container) error {
	var errs []error

	if err := c.Server.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("server forced to shutdown: %w", err))
	} else {
		c.Logger.Info("server stopped gracefully")
	}

	c.Hub.Close()

	if err := c.GRPCServer.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("stop grpc server: %w", err))
	}

	if err := c.Consumer.Stop(ctx); err != nil {
		errs = append(errs, fmt.Errorf("stop commands consumer: %w", err))
	}

	if err := c.PositionsPoller.Stop(ctx); err != nil {
		errs = append(errs, fmt.Errorf("stop positions poller: %w", err))
	}

	if err := c.Close(ctx); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}
