package services

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strconv"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
)

// upsertMinVersion is the minimum server version that supports
// `InsertMode.UPSERT` on the bulk-import RPCs. Older servers ignore the
// unknown enum value and silently downgrade to Normal, surfacing a confusing
// "duplicate _id" error on the very write the user meant to merge.
//
// See `GQLDB-6.1.149-DRIVER-AND-TEST-HANDOFF-2026-05-05.md` (Test plan section D).
var upsertMinVersion = [3]int{6, 1, 149}

var versionRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// parseVersion extracts the leading major.minor.patch from a server version
// string. Returns [0,0,0] when the input is empty or does not match —
// treated as "unknown / pre-6.1.149" by the gate.
func parseVersion(s string) [3]int {
	m := versionRe.FindStringSubmatch(s)
	if len(m) != 4 {
		return [3]int{0, 0, 0}
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return [3]int{a, b, c}
}

// versionGTE reports whether `actual` is >= `required` componentwise.
func versionGTE(actual, required [3]int) bool {
	for i := 0; i < 3; i++ {
		if actual[i] != required[i] {
			return actual[i] > required[i]
		}
	}
	return true
}

// requireUpsertSupport raises an error if `mode` is UPSERT and the
// connected server is older than 6.1.149.
//
// Server >= 6.1.154 reports the real version in
// LoginResponse.server_version (e.g. "gqldb-grpc 6.1.154 ..."). Older
// servers either return a placeholder "1.0.0" or leave the field empty —
// both are now treated as "definitely older than 6.1.149" and rejected.
// (Earlier versions of this gate let those cases pass through; that
// workaround was removed once 6.1.154+ started populating the field
// correctly.)
func (s *DataService) requireUpsertSupport(mode pb.InsertMode) error {
	if mode != pb.InsertMode_INSERT_MODE_UPSERT {
		return nil
	}
	var serverVer string
	if s.ctx != nil && s.ctx.GetServerVersion != nil {
		serverVer = s.ctx.GetServerVersion()
	}
	if !versionGTE(parseVersion(serverVer), upsertMinVersion) {
		got := serverVer
		if got == "" {
			got = "unknown"
		}
		return fmt.Errorf("InsertMode.UPSERT requires server >= %d.%d.%d, connected server reports %s",
			upsertMinVersion[0], upsertMinVersion[1], upsertMinVersion[2], got)
	}
	return nil
}

// DataService handles node/edge insert/delete/export operations.
type DataService struct {
	ctx *ServiceContext
}

// NewDataService creates a new DataService.
func NewDataService(ctx *ServiceContext) *DataService {
	return &DataService{
		ctx: ctx,
	}
}

// NodeData represents node data for insertion (mirrors main package).
type NodeData struct {
	ID         string
	Labels     []string
	Properties map[string]interface{}
}

// EdgeData represents edge data for insertion (mirrors main package).
type EdgeData struct {
	ID         string
	Label      string
	From       string
	To         string
	Properties map[string]interface{}
}

// InsertNodesResult represents the result of inserting nodes.
type InsertNodesResult struct {
	Success      bool
	NodeIDs      []string
	NodesCreated int64
	Message      string
	Warnings     []string
}

// InsertEdgesResult represents the result of inserting edges.
type InsertEdgesResult struct {
	Success      bool
	EdgeIDs      []string
	EdgesCreated int64
	Message      string
	SkippedCount int64
	Warnings     []string
}

// InsertNodesConfig represents configuration for inserting nodes.
// See types.InsertNodesConfig for semantic docs.
type InsertNodesConfig struct {
	Mode                pb.InsertMode
	BulkImportSessionID string
}

// InsertEdgesConfig represents configuration for inserting edges.
// See types.InsertEdgesConfig for semantic docs.
type InsertEdgesConfig struct {
	SkipInvalidNodes    bool
	Mode                pb.InsertMode
	BulkImportSessionID string
}

// InsertNodes inserts multiple nodes into a graph.
func (s *DataService) InsertNodes(ctx context.Context, graphName string, nodes []*NodeData, config *InsertNodesConfig,
	convertProps func(map[string]interface{}) (map[string]*pb.TypedValue, error)) (*InsertNodesResult, error) {

	if config != nil {
		if err := s.requireUpsertSupport(config.Mode); err != nil {
			return nil, err
		}
	}

	ctx = s.ctx.WithSessionMetadata(ctx)

	pbNodes := make([]*pb.NodeData, len(nodes))
	for i, n := range nodes {
		props, err := convertProps(n.Properties)
		if err != nil {
			return nil, err
		}
		pbNodes[i] = &pb.NodeData{
			Id:         n.ID,
			Labels:     n.Labels,
			Properties: props,
		}
	}

	req := &pb.InsertNodesRequest{
		GraphName: graphName,
		Nodes:     pbNodes,
	}

	// Set options and bulk import session ID if provided
	if config != nil {
		// Always set options when config is provided
		req.Options = &pb.BulkCreateNodesOptions{
			Mode: config.Mode,
		}
		if config.BulkImportSessionID != "" {
			req.BulkImportSessionId = config.BulkImportSessionID
		}
	} else {
		// ALWAYS provide options, even when config is nil (defensive programming)
		req.Options = &pb.BulkCreateNodesOptions{}
	}

	resp, err := s.ctx.DataClient.InsertNodes(ctx, req)
	if err != nil {
		return nil, err
	}

	s.ctx.UpdateActivity()
	return &InsertNodesResult{
		Success:      resp.Success,
		NodeIDs:      resp.NodeIds,
		NodesCreated: resp.NodeCount,
		Message:      resp.Message,
		Warnings:     append([]string(nil), resp.GetWarnings()...),
	}, nil
}

// InsertEdges inserts multiple edges into a graph.
func (s *DataService) InsertEdges(ctx context.Context, graphName string, edges []*EdgeData, config *InsertEdgesConfig,
	convertProps func(map[string]interface{}) (map[string]*pb.TypedValue, error)) (*InsertEdgesResult, error) {

	if config != nil {
		if err := s.requireUpsertSupport(config.Mode); err != nil {
			return nil, err
		}
	}

	ctx = s.ctx.WithSessionMetadata(ctx)

	pbEdges := make([]*pb.EdgeData, len(edges))
	for i, e := range edges {
		props, err := convertProps(e.Properties)
		if err != nil {
			return nil, err
		}
		pbEdges[i] = &pb.EdgeData{
			Id:         e.ID,
			Label:      e.Label,
			FromNodeId: e.From,
			ToNodeId:   e.To,
			Properties: props,
		}
	}

	req := &pb.InsertEdgesRequest{
		GraphName: graphName,
		Edges:     pbEdges,
	}

	// Set options and bulk import session ID if provided
	if config != nil {
		// Always set options when config is provided
		req.Options = &pb.BulkCreateEdgesOptions{
			SkipInvalidNodes: config.SkipInvalidNodes,
			Mode:             config.Mode,
		}
		if config.BulkImportSessionID != "" {
			req.BulkImportSessionId = config.BulkImportSessionID
		}
	} else {
		// ALWAYS provide options, even when config is nil (defensive programming)
		req.Options = &pb.BulkCreateEdgesOptions{}
	}

	resp, err := s.ctx.DataClient.InsertEdges(ctx, req)
	if err != nil {
		return nil, err
	}

	s.ctx.UpdateActivity()
	return &InsertEdgesResult{
		Success:      resp.Success,
		EdgeIDs:      resp.EdgeIds,
		EdgesCreated: resp.EdgeCount,
		Message:      resp.Message,
		SkippedCount: resp.SkippedCount,
		Warnings:     append([]string(nil), resp.GetWarnings()...),
	}, nil
}

// DeleteNodes / DeleteEdges no longer go through the gRPC DataService
// DeleteNodes / DeleteEdges RPCs (those proto methods are being removed
// server-side). The public delete API lives on Client as
// DeleteNodesByIDs / DeleteNodesByCondition / DeleteEdgesByIDs /
// DeleteEdgesByCondition, which emit GQL and return a full *Response.

// ExportConfig represents configuration for the Export operation.
type ExportConfig struct {
	GraphName       string
	BatchSize       int32
	ExportNodes     bool
	ExportEdges     bool
	NodeLabels      []string
	EdgeLabels      []string
	IncludeMetadata bool
}

// ExportChunk represents a chunk of exported data.
type ExportChunk struct {
	Data    []byte
	IsFinal bool
	Stats   *ExportStats
}

// ExportStats contains export statistics, with the server's completeness
// report (expected and skipped counts, warnings) when it sends one.
type ExportStats struct {
	NodesExported int64
	EdgesExported int64
	BytesWritten  int64
	DurationMs    int64
	NodesExpected int64
	EdgesExpected int64
	NodesSkipped  int64
	EdgesSkipped  int64
	Warnings      []string
}

// Export exports graph data in JSON Lines format (streaming).

// incompleteUTF8Tail reports how many trailing bytes of data begin a UTF-8
// character that is not all here yet; 0 when data ends on a character boundary.
//
// The export stream is split by size, not by character, so a chunk can end in
// the middle of a multi-byte character. A caller who turns one chunk into a
// string on its own then gets U+FFFD where the character was — Go's string
// conversion substitutes rather than complains. The stream loop uses this to
// hold those bytes back and put them at the front of the next chunk, which
// leaves every chunk decodable on its own and their concatenation unchanged.
//
// A lead byte is 0xxxxxxx (one byte) or 11xxxxxx (two to four); 10xxxxxx is a
// continuation, and at most three can be outstanding.
func incompleteUTF8Tail(data []byte) int {
	limit := len(data)
	if limit > 4 {
		limit = 4
	}
	for back := 1; back <= limit; back++ {
		b := data[len(data)-back]
		if b&0xC0 == 0x80 {
			continue // a continuation byte; keep walking back
		}
		var needed int
		switch {
		case b < 0x80:
			needed = 1
		case b >= 0xF0:
			needed = 4
		case b >= 0xE0:
			needed = 3
		case b >= 0xC0:
			needed = 2
		default:
			return 0 // not a lead byte either: malformed, leave it
		}
		if back < needed {
			return back
		}
		return 0
	}
	return 0
}

func (s *DataService) Export(ctx context.Context, config *ExportConfig, callback func(*ExportChunk) error) error {
	if config == nil {
		config = &ExportConfig{}
	}
	if config.GraphName == "" {
		return fmt.Errorf("graph name is required")
	}
	if callback == nil {
		return fmt.Errorf("callback must not be nil")
	}

	streamCtx, cancel := context.WithCancel(s.ctx.WithSessionMetadata(ctx))
	defer cancel()

	req := &pb.ExportRequest{
		GraphName:       config.GraphName,
		BatchSize:       config.BatchSize,
		ExportNodes:     config.ExportNodes,
		ExportEdges:     config.ExportEdges,
		NodeLabels:      config.NodeLabels,
		EdgeLabels:      config.EdgeLabels,
		IncludeMetadata: config.IncludeMetadata,
	}

	stream, err := s.ctx.DataClient.Export(streamCtx, req)
	if err != nil {
		return err
	}

	// Bytes held back from the previous chunk: the stream is split by size, so
	// a chunk can end mid-character. They go at the front of the next one.
	var carry []byte

	for {
		resp, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}

		data := resp.Data
		if len(carry) > 0 {
			data = append(append([]byte(nil), carry...), data...)
			carry = nil
		}
		if !resp.IsFinal {
			// On the final chunk nothing is held back: if the stream really
			// ended mid-character the data is malformed, and handing it over
			// beats swallowing it.
			if held := incompleteUTF8Tail(data); held > 0 {
				carry = append([]byte(nil), data[len(data)-held:]...)
				data = data[:len(data)-held]
			}
		}

		chunk := &ExportChunk{
			Data:    data,
			IsFinal: resp.IsFinal,
		}

		// Convert stats if present (in final message)
		if resp.Stats != nil {
			chunk.Stats = &ExportStats{
				NodesExported: resp.Stats.NodesExported,
				EdgesExported: resp.Stats.EdgesExported,
				BytesWritten:  resp.Stats.BytesWritten,
				DurationMs:    resp.Stats.DurationMs,
				NodesExpected: resp.Stats.NodesExpected,
				EdgesExpected: resp.Stats.EdgesExpected,
				NodesSkipped:  resp.Stats.NodesSkipped,
				EdgesSkipped:  resp.Stats.EdgesSkipped,
				Warnings:      resp.Stats.Warnings,
			}
		}

		if err := callback(chunk); err != nil {
			return err
		}

		if resp.IsFinal {
			// Drain the trailing EOF so gRPC closes the stream cleanly and
			// fires OnFinish synchronously before defer cancel() runs.
			_, _ = stream.Recv()
			break
		}
	}

	s.ctx.UpdateActivity()
	return nil
}
