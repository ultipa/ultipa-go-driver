package services

import (
	"context"
	"io"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"github.com/ultipa/ultipa-go-driver/v6/types"
)

// HealthService handles health check operations.
type HealthService struct {
	ctx *ServiceContext
}

// NewHealthService creates a new HealthService.
func NewHealthService(ctx *ServiceContext) *HealthService {
	return &HealthService{
		ctx: ctx,
	}
}

// HealthCheck performs a health check for a service.
func (s *HealthService) HealthCheck(ctx context.Context, service string) (int32, error) {
	res, err := s.HealthCheckDetails(ctx, service)
	if err != nil {
		return 0, err
	}
	return int32(res.Status), nil
}

// HealthCheckDetails performs a health check and returns the full response
// including degraded/unavailable graph lists and summary message.
func (s *HealthService) HealthCheckDetails(ctx context.Context, service string) (*types.HealthCheckResult, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.HealthCheckRequest{
		Service: service,
	}

	resp, err := s.ctx.HealthClient.Check(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	degraded := make([]types.GraphHealth, len(resp.GetDegradedGraphs()))
	for i, g := range resp.GetDegradedGraphs() {
		degraded[i] = types.GraphHealth{
			Graph:  g.GetGraph(),
			Reason: g.GetReason(),
		}
	}
	unavailable := make([]types.GraphHealth, len(resp.GetUnavailableGraphs()))
	for i, g := range resp.GetUnavailableGraphs() {
		unavailable[i] = types.GraphHealth{
			Graph:  g.GetGraph(),
			Reason: g.GetReason(),
		}
	}

	return &types.HealthCheckResult{
		Status:            types.HealthStatus(HealthStatusFromProto(resp.Status)),
		DegradedGraphs:    degraded,
		UnavailableGraphs: unavailable,
		Message:           resp.GetMessage(),
	}, nil
}

// Watch watches the health status of a service and streams status changes.
func (s *HealthService) Watch(ctx context.Context, service string, callback func(int32) error) error {
	streamCtx, cancel := context.WithCancel(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.HealthCheckRequest{
		Service: service,
	}

	stream, err := s.ctx.HealthClient.Watch(streamCtx, req)
	if err != nil {
		return err
	}

	for {
		resp, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}

		status := HealthStatusFromProto(resp.Status)
		if err := callback(status); err != nil {
			return err
		}
	}

	return nil
}
