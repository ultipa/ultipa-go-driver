package services

import (
	"context"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"github.com/ultipa/ultipa-go-driver/v6/types"
)

// GraphService handles graph management operations.
type GraphService struct {
	ctx *ServiceContext
}

// NewGraphService creates a new GraphService.
func NewGraphService(ctx *ServiceContext) *GraphService {
	return &GraphService{
		ctx: ctx,
	}
}

// GraphInfo represents graph metadata (mirrors main package).
type GraphInfo struct {
	Name        string
	GraphType   types.GraphType
	NodeCount   int64
	EdgeCount   int64
	Description string
	Warnings    []string
}

// CreateGraph creates a new graph.
func (s *GraphService) CreateGraph(ctx context.Context, name string, graphType types.GraphType, description string) (bool, string, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.CreateGraphRequest{
		Name:        name,
		GraphType:   GraphTypeToProto(graphType),
		Description: description,
	}

	resp, err := s.ctx.GraphClient.CreateGraph(rpcCtx, req)
	if err != nil {
		return false, "", err
	}

	return resp.Success, resp.Message, nil
}

// DropGraph deletes a graph.
func (s *GraphService) DropGraph(ctx context.Context, name string, ifExists bool) (bool, string, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.DropGraphRequest{
		Name:     name,
		IfExists: ifExists,
	}

	resp, err := s.ctx.GraphClient.DropGraph(rpcCtx, req)
	if err != nil {
		return false, "", err
	}

	if resp.Success && name != "" && s.ctx.GetDefaultGraph != nil && s.ctx.SetDefaultGraph != nil && name == s.ctx.GetDefaultGraph() {
		s.ctx.SetDefaultGraph("")
	}

	return resp.Success, resp.Message, nil
}

// UseGraph sets the current graph for the session.
func (s *GraphService) UseGraph(ctx context.Context, name string) (bool, string, error) {
	res, err := s.UseGraphWithResult(ctx, name)
	if err != nil {
		return false, "", err
	}
	return res.Success, res.Message, nil
}

// UseGraphWithResult sets the current graph for the session and returns the
// full server response including warnings and timing.
func (s *GraphService) UseGraphWithResult(ctx context.Context, name string) (*types.UseGraphResult, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.UseGraphRequest{
		Name:      name,
		SessionId: s.ctx.GetSessionID(),
	}

	resp, err := s.ctx.GraphClient.UseGraph(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	if resp.Success && s.ctx.SetDefaultGraph != nil {
		s.ctx.SetDefaultGraph(name)
	}

	return &types.UseGraphResult{
		Success:       resp.Success,
		Message:       resp.Message,
		Warnings:      append([]string(nil), resp.GetWarnings()...),
		TimeCostNs:    resp.GetTimeCostNs(),
		DiskCostNs:    resp.GetDiskCostNs(),
		ComputeCostNs: resp.GetComputeCostNs(),
	}, nil
}

// ListGraphs returns all available graphs.
func (s *GraphService) ListGraphs(ctx context.Context) ([]*GraphInfo, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.ListGraphsRequest{}

	resp, err := s.ctx.GraphClient.ListGraphs(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	graphs := make([]*GraphInfo, len(resp.Graphs))
	for i, g := range resp.Graphs {
		graphs[i] = &GraphInfo{
			Name:        g.Name,
			GraphType:   types.GraphType(g.GraphType),
			NodeCount:   g.NodeCount,
			EdgeCount:   g.EdgeCount,
			Description: g.Description,
		}
	}

	return graphs, nil
}

// GetGraphInfo returns information about a specific graph.
func (s *GraphService) GetGraphInfo(ctx context.Context, name string) (*GraphInfo, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.GetGraphInfoRequest{
		Name: name,
	}

	resp, err := s.ctx.GraphClient.GetGraphInfo(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	if resp.Info == nil {
		return nil, nil
	}

	return &GraphInfo{
		Name:        resp.Info.Name,
		GraphType:   types.GraphType(resp.Info.GraphType),
		NodeCount:   resp.Info.NodeCount,
		EdgeCount:   resp.Info.EdgeCount,
		Description: resp.Info.Description,
		Warnings:    append([]string(nil), resp.GetWarnings()...),
	}, nil
}
