package services

import (
	"context"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
)

// TransactionService handles transaction operations.
type TransactionService struct {
	ctx *ServiceContext
}

// NewTransactionService creates a new TransactionService.
func NewTransactionService(ctx *ServiceContext) *TransactionService {
	return &TransactionService{
		ctx: ctx,
	}
}

// Transaction represents a database transaction (mirrors main package).
type Transaction struct {
	ID        uint64
	SessionID uint64
	GraphName string
	ReadOnly  bool
	Timeout   time.Duration
}

// TransactionInfo represents transaction metadata (mirrors main package).
type TransactionInfo struct {
	TransactionID uint64
	SessionID     uint64
	GraphName     string
	ReadOnly      bool
	CreatedAt     int64
	DurationMs    int64
	InternalTxID  string
}

// BeginTransactionResult contains the result of beginning a transaction.
type BeginTransactionResult struct {
	TransactionID uint64
	SessionID     uint64
	GraphName     string
	ReadOnly      bool
	Timeout       time.Duration
}

// BeginTransaction starts a new transaction.
func (s *TransactionService) BeginTransaction(ctx context.Context, graphName string, readOnly bool, timeout int) (*BeginTransactionResult, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.BeginRequest{
		SessionId: s.ctx.GetSessionID(),
		GraphName: graphName,
		ReadOnly:  readOnly,
		Timeout:   int32(timeout),
	}

	resp, err := s.ctx.TransactionClient.Begin(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	return &BeginTransactionResult{
		TransactionID: resp.TransactionId,
		SessionID:     s.ctx.GetSessionID(),
		GraphName:     graphName,
		ReadOnly:      readOnly,
		Timeout:       time.Duration(timeout) * time.Second,
	}, nil
}

// Commit commits a transaction.
func (s *TransactionService) Commit(ctx context.Context, transactionID uint64) (bool, error) {
	r, err := s.CommitWithResult(ctx, transactionID)
	if err != nil {
		return false, err
	}
	return r.Success, nil
}

// CommitResult is the server's answer to a commit.
type CommitResult struct {
	Success bool
	Message string
	// Warnings of a commit that stored the transaction's changes and could not
	// finish something after them (an index that missed a change, the lookup
	// of edges by _id rebuilt at the next open). The commit succeeded: do not
	// run the transaction again. Empty from a server older than the field.
	Warnings      []string
	TimeCostNs    int64
	DiskCostNs    int64
	ComputeCostNs int64
}

// CommitWithResult commits a transaction and returns the server's answer,
// warnings included.
func (s *TransactionService) CommitWithResult(ctx context.Context, transactionID uint64) (*CommitResult, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.CommitRequest{
		SessionId:     s.ctx.GetSessionID(),
		TransactionId: transactionID,
	}

	resp, err := s.ctx.TransactionClient.Commit(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	return &CommitResult{
		Success:       resp.Success,
		Message:       resp.Message,
		Warnings:      append([]string(nil), resp.Warnings...),
		TimeCostNs:    resp.TimeCostNs,
		DiskCostNs:    resp.DiskCostNs,
		ComputeCostNs: resp.ComputeCostNs,
	}, nil
}

// Rollback aborts a transaction.
func (s *TransactionService) Rollback(ctx context.Context, transactionID uint64) (bool, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.RollbackRequest{
		SessionId:     s.ctx.GetSessionID(),
		TransactionId: transactionID,
	}

	resp, err := s.ctx.TransactionClient.Rollback(rpcCtx, req)
	if err != nil {
		return false, err
	}

	return resp.Success, nil
}

// ListTransactions returns active transactions.
func (s *TransactionService) ListTransactions(ctx context.Context) ([]*TransactionInfo, error) {
	rpcCtx, cancel := s.ctx.WithDefaultTimeout(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.ListTransactionsRequest{
		SessionId: s.ctx.GetSessionID(),
	}

	resp, err := s.ctx.TransactionClient.ListTransactions(rpcCtx, req)
	if err != nil {
		return nil, err
	}

	txs := make([]*TransactionInfo, len(resp.Transactions))
	for i, t := range resp.Transactions {
		txs[i] = &TransactionInfo{
			TransactionID: t.TransactionId,
			SessionID:     t.SessionId,
			GraphName:     t.GraphName,
			ReadOnly:      t.ReadOnly,
			CreatedAt:     t.CreatedAt,
			DurationMs:    t.DurationMs,
			InternalTxID:  t.InternalTxId,
		}
	}

	return txs, nil
}
