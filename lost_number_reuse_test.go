package gqldb

import (
	"context"
	"strings"
	"testing"
)

// A server after a restart numbers its transactions from the start again, so
// it can hand out the number of a transaction this client marked lost (its
// sign-in expired). Recorded, every call of the new transaction was refused
// as lost. Now such a new, empty transaction is rolled back on the server and
// the server is asked again; the lost record is kept, so a late call of the
// lost transaction still never reaches the new one.
func TestBeginTransaction_ServerReusesALostNumber(t *testing.T) {
	numbers := []uint64{8, 8, 9} // the second Begin, after the "restart", hands out 8 again
	f := &bulkFake{beginFn: func(n int) uint64 { return numbers[min(n, len(numbers))-1] }}
	client := startBulkFake(t, f)
	ctx := context.Background()

	lost, err := client.BeginTransaction(ctx, "g", false, 30)
	if err != nil {
		t.Fatal(err)
	}
	client.txManager.MarkSignInLost(lost.ID)

	tx, err := client.BeginTransaction(ctx, "g", false, 30)
	if err != nil {
		t.Fatalf("begin after the server handed out the lost number again: %v", err)
	}
	if tx.ID != 9 {
		t.Fatalf("the new transaction is number %d, want 9 (8 names the lost one)", tx.ID)
	}
	if _, err := client.Gql(ctx, "INSERT (:A)", &QueryConfig{TransactionID: tx.ID}); err != nil {
		t.Errorf("a statement of the new transaction: %v", err)
	}
	_, _, _, _, rollbacks, begins, _, _ := f.counts()
	if begins != 3 || rollbacks != 1 {
		t.Errorf("%d Begins and %d Rollbacks reached the server, want 3 and 1 (the reused 8 rolled back)", begins, rollbacks)
	}
	if !client.txManager.IsSignInLost(8) {
		t.Errorf("the lost record of 8 was dropped: a late call of the lost transaction could reach a new one")
	}
}

// A server that keeps handing out taken numbers: the driver gives up after
// the numbers it holds plus two tries, with every new transaction rolled back.
func TestBeginTransaction_GivesUpOnAServerThatKeepsReusing(t *testing.T) {
	f := &bulkFake{beginFn: func(int) uint64 { return 8 }}
	client := startBulkFake(t, f)
	ctx := context.Background()
	if _, err := client.BeginTransaction(ctx, "g", false, 30); err != nil {
		t.Fatal(err)
	}
	_, err := client.BeginTransaction(ctx, "g", false, 30)
	if err == nil || !strings.Contains(err.Error(), "times in a row") {
		t.Fatalf("err %v, want the driver to give up naming the repeated number", err)
	}
	_, _, _, _, rollbacks, begins, _, _ := f.counts()
	if begins != 1+3 || rollbacks != 3 {
		t.Errorf("%d Begins and %d Rollbacks, want 4 and 3 (one held number + 2 tries)", begins, rollbacks)
	}
}
