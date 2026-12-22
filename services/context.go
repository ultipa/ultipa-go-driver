package services

import (
	"context"
	"strconv"
	"sync/atomic"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"google.golang.org/grpc/metadata"
)

// ServiceContext provides shared dependencies for all services.
type ServiceContext struct {
	// gRPC service clients
	SessionClient     pb.SessionServiceClient
	QueryClient       pb.QueryServiceClient
	DataClient        pb.DataServiceClient
	GraphClient       pb.GraphServiceClient
	TransactionClient pb.TransactionServiceClient
	HealthClient      pb.HealthClient
	AdminClient       pb.AdminServiceClient
	BulkImportClient  pb.BulkImportServiceClient
	LoaderClient      pb.LoaderServiceClient

	// Session and config accessors
	GetSessionID         func() uint64
	GetServerVersion     func() string
	GetClientSessionID   func() string
	GetDefaultGraph      func() string
	GetTimeout           func() int
	GetTimeoutDuration   func() time.Duration
	SetDefaultGraph      func(name string)
	UpdateActivity       func()
	IsLoggedIn           func() bool

	// ExtraMetadata are key/value pairs sent with the session headers on
	// every call that WithSessionMetadata prepares (the driver's
	// identification header). Set before the first call.
	ExtraMetadata []string

	sessionMD atomic.Pointer[sessionMetadata]
	queryMD   atomic.Pointer[sessionMetadata]
}

// WithSessionMetadata adds session-id (legacy) and, when present, the new
// `x-ultipa-session-id` (transaction-branch §2.1) headers to the outgoing
// gRPC metadata, with the ExtraMetadata pairs.
//
// The metadata is built once for a sign-in and client session id and reused
// by every call until either changes: building it per call (a formatted
// number, a map, lower-cased keys) was a third of the driver's own
// allocations on a short query (F42). gRPC only reads outgoing metadata, so
// one copy is shared by concurrent calls; nothing may modify it.
func (sc *ServiceContext) WithSessionMetadata(ctx context.Context) context.Context {
	sid := sc.GetSessionID()
	csid := ""
	if sc.GetClientSessionID != nil {
		csid = sc.GetClientSessionID()
	}
	m := sc.sessionMD.Load()
	if m == nil || m.sid != sid || m.csid != csid {
		pairs := []string{"session-id", strconv.FormatUint(sid, 10)}
		if csid != "" {
			pairs = append(pairs, "x-ultipa-session-id", csid)
		}
		pairs = append(pairs, sc.ExtraMetadata...)
		m = &sessionMetadata{sid: sid, csid: csid, md: metadata.Pairs(pairs...)}
		sc.sessionMD.Store(m)
	}
	ctx = mergeOutgoingMetadata(ctx, m.md)
	if len(sc.ExtraMetadata) > 0 {
		ctx = context.WithValue(ctx, extraMetadataKey{}, true)
	}
	return ctx
}

// WithQuerySessionMetadata adds session metadata plus `x-gqldb-capabilities: wide-counts`
// for Gql and GqlStream RPCs. Like WithSessionMetadata, the metadata map is cached per
// sign-in / client session id so unary Gql incurs zero extra allocations (F42).
func (sc *ServiceContext) WithQuerySessionMetadata(ctx context.Context) context.Context {
	sid := sc.GetSessionID()
	csid := ""
	if sc.GetClientSessionID != nil {
		csid = sc.GetClientSessionID()
	}
	m := sc.queryMD.Load()
	if m == nil || m.sid != sid || m.csid != csid {
		pairs := []string{"session-id", strconv.FormatUint(sid, 10)}
		if csid != "" {
			pairs = append(pairs, "x-ultipa-session-id", csid)
		}
		pairs = append(pairs, sc.ExtraMetadata...)
		pairs = append(pairs, CapabilitiesHeader, CapabilityWideCounts)
		m = &sessionMetadata{sid: sid, csid: csid, md: metadata.Pairs(pairs...)}
		sc.queryMD.Store(m)
	}
	ctx = mergeOutgoingMetadata(ctx, m.md)
	if len(sc.ExtraMetadata) > 0 {
		ctx = context.WithValue(ctx, extraMetadataKey{}, true)
	}
	return ctx
}

// WithSessionMetadataFor adds outgoing metadata using an explicit session ID
// (e.g., a follower's per-node session for HA follower reads) without mutating
// the ServiceContext's cached leader session metadata. Existing caller outgoing
// metadata (such as traceparent) is preserved.
func (sc *ServiceContext) WithSessionMetadataFor(ctx context.Context, sid uint64) context.Context {
	csid := ""
	if sc.GetClientSessionID != nil {
		csid = sc.GetClientSessionID()
	}
	pairs := []string{"session-id", strconv.FormatUint(sid, 10)}
	if csid != "" {
		pairs = append(pairs, "x-ultipa-session-id", csid)
	}
	pairs = append(pairs, sc.ExtraMetadata...)
	ctx = mergeOutgoingMetadata(ctx, metadata.Pairs(pairs...))
	if len(sc.ExtraMetadata) > 0 {
		ctx = context.WithValue(ctx, extraMetadataKey{}, true)
	}
	return ctx
}

// WithQuerySessionMetadataFor adds outgoing metadata using an explicit session ID
// plus `x-gqldb-capabilities: wide-counts` for HA follower Gql reads.
func (sc *ServiceContext) WithQuerySessionMetadataFor(ctx context.Context, sid uint64) context.Context {
	csid := ""
	if sc.GetClientSessionID != nil {
		csid = sc.GetClientSessionID()
	}
	pairs := []string{"session-id", strconv.FormatUint(sid, 10)}
	if csid != "" {
		pairs = append(pairs, "x-ultipa-session-id", csid)
	}
	pairs = append(pairs, sc.ExtraMetadata...)
	pairs = append(pairs, CapabilitiesHeader, CapabilityWideCounts)
	ctx = mergeOutgoingMetadata(ctx, metadata.Pairs(pairs...))
	if len(sc.ExtraMetadata) > 0 {
		ctx = context.WithValue(ctx, extraMetadataKey{}, true)
	}
	return ctx
}

// mergeOutgoingMetadata attaches md to ctx's outgoing gRPC metadata. When ctx
// carries no outgoing metadata (the common path), md is attached directly with
// zero extra allocations. When caller metadata is present (e.g. traceparent),
// it is copied and merged with md taking precedence for session/driver headers,
// while x-gqldb-capabilities values are appended so existing capabilities
// (such as bulk-progress) are never overwritten.
func mergeOutgoingMetadata(ctx context.Context, md metadata.MD) context.Context {
	existing, ok := metadata.FromOutgoingContext(ctx)
	if !ok || len(existing) == 0 {
		return metadata.NewOutgoingContext(ctx, md)
	}
	merged := existing.Copy()
	for k, v := range md {
		if k == CapabilitiesHeader && len(merged[k]) > 0 {
			merged[k] = append(merged[k], v...)
		} else {
			merged[k] = v
		}
	}
	return metadata.NewOutgoingContext(ctx, merged)
}

// sessionMetadata is the outgoing metadata of one sign-in and client session id.
type sessionMetadata struct {
	sid  uint64
	csid string
	md   metadata.MD
}

type extraMetadataKey struct{}

// HasExtraMetadata reports whether ctx's outgoing metadata was set by
// WithSessionMetadata and so already carries ServiceContext.ExtraMetadata: an
// interceptor that adds the same pairs to every call can skip such a call.
func HasExtraMetadata(ctx context.Context) bool {
	return ctx.Value(extraMetadataKey{}) != nil
}

// defaultTimeoutDuration returns the configured default client timeout.
// Returns 0 when no default timeout is configured ("no timeout").
func (sc *ServiceContext) defaultTimeoutDuration() time.Duration {
	if sc == nil {
		return 0
	}
	if sc.GetTimeoutDuration != nil {
		return sc.GetTimeoutDuration()
	}
	if sc.GetTimeout != nil {
		if secs := sc.GetTimeout(); secs > 0 {
			return time.Duration(secs) * time.Second
		}
	}
	return 0
}

// WithDeadline attaches a timeout of d to ctx unless d <= 0 or ctx already
// carries an equal or tighter deadline. Always returns a non-nil CancelFunc.
func WithDeadline(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= d {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// WithDefaultTimeout attaches the client's configured Timeout as a gRPC
// deadline when ctx has no deadline and the configured Timeout > 0. An
// explicit caller deadline on ctx always takes precedence.
func (sc *ServiceContext) WithDefaultTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	d := sc.defaultTimeoutDuration()
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}
