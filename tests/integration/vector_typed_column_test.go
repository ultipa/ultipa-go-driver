//go:build integration

package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	gqldb "github.com/ultipa/ultipa-go-driver/v6"
)

// Characterization test for a typed vector column VECTOR(N, ELEMTYPE).
// Current SERVER behavior (verified 6.2.109 + 6.3.1): dimension N is enforced,
// but the element type is NOT — float values are accepted into VECTOR(3, INTEGER)
// and stored as-is (no reject, no coercion). Flip these assertions once the server
// decides enforcement. See server_issue_vector_element_type_not_enforced.md.
func TestVectorElementTypeNotEnforced(t *testing.T) {
	if testClient == nil {
		t.Skip("Auth client not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	graphName := "test_vecelem_" + time.Now().Format("20060102150405")
	if _, err := testClient.Gql(ctx,
		fmt.Sprintf("CREATE GRAPH %s {NODE A ({embedding VECTOR(3, INTEGER)})}", graphName), nil); err != nil {
		t.Fatalf("CreateGraph with typed vector failed: %v", err)
	}
	defer dropTestGraph(graphName)

	cfg := &gqldb.QueryConfig{GraphName: graphName}

	if _, err := testClient.Gql(ctx, "INSERT (n:A {embedding: ai.vector([0.12, 0.45, 0.78])}) RETURN n", cfg); err == nil || !strings.Contains(err.Error(), "VECTOR") {
		t.Fatalf("invalid INTEGER vector must be rejected: %v", err)
	}
	r, err := testClient.Gql(ctx, "MATCH (n:A) RETURN n", cfg)
	if err != nil || r.RowCount != 0 {
		t.Fatalf("rejected write stored a node: %v", err)
	}
	r, err = testClient.Gql(ctx, "INSERT (n:A {embedding: ai.vector([1, 2, 3])}) RETURN n", cfg)
	if err != nil || r.RowCount != 1 {
		t.Fatalf("valid INTEGER vector failed: %v", err)
	}

	// Dimension IS enforced: wrong length is rejected.
	if _, err := testClient.Gql(ctx,
		"INSERT (n:A {embedding: ai.vector([1.0, 2.0])}) RETURN n", cfg); err == nil {
		t.Errorf("dimension mismatch (2 vs VECTOR(3)) should be rejected, but insert succeeded")
	}
}
