package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
)

type Interceptors struct {
	Unary  []grpc.UnaryServerInterceptor
	Stream []grpc.StreamServerInterceptor
}

type Server struct {
	grpc   *grpc.Server
	health *health.Server
	logger *slog.Logger
}

func New(trips tripv1.TripServiceServer, logger *slog.Logger, interceptors Interceptors) *Server {
	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(interceptors.Unary...),
		grpc.ChainStreamInterceptor(interceptors.Stream...),
	)

	tripv1.RegisterTripServiceServer(srv, trips)

	healthServer := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthServer)
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthServer.SetServingStatus(tripv1.TripService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)

	reflection.Register(srv)

	return &Server{grpc: srv, health: healthServer, logger: logger}
}

func (s *Server) Serve(lis net.Listener) error {
	s.logger.Info("grpc server started", "addr", lis.Addr().String())

	if err := s.grpc.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve grpc: %w", err)
	}
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.health.Shutdown()

	stopped := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(stopped)
	}()

	select {
	case <-stopped:
		s.logger.InfoContext(ctx, "grpc server stopped gracefully")
		return nil
	case <-ctx.Done():
		s.grpc.Stop()
		<-stopped
		return fmt.Errorf("grpc server forced to stop: %w", ctx.Err())
	}
}
