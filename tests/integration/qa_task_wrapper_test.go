//go:build integration

package integration

import (
	"context"
	"fmt"
	gqldb "github.com/ultipa/ultipa-go-driver/v6"
	"strings"
	"testing"
	"time"
)

func TestQA630TaskWrapper(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	g := fmt.Sprintf("qa_task_%d", time.Now().UnixNano())
	id := ""
	defer func() {
		if id != "" {
			noAuthClient.Gql(ctx, "DELETE TASK '"+id+"'", nil)
		}
		noAuthClient.UseGraph(ctx, "default")
		noAuthClient.DropGraph(ctx, g, true)
	}()
	if e := noAuthClient.CreateGraph(ctx, g, gqldb.GraphTypeOpen, ""); e != nil {
		t.Fatal(e)
	}
	if _, e := noAuthClient.Gql(ctx, "INSERT (:N {_id:'n1'})", &gqldb.QueryConfig{GraphName: g}); e != nil {
		t.Fatal(e)
	}
	if _, e := noAuthClient.Gql(ctx, "COMPACT GRAPH "+g+" ASYNC", nil); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 100; i++ {
		ts, e := noAuthClient.ShowTasks(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		for _, task := range ts {
			if strings.Contains(task.Query, g) && task.Status != "running" && task.Status != "pending" {
				id = task.TaskId
			}
		}
		if id != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("registered completed task missing")
	}
	if _, e := noAuthClient.Gql(ctx, "STOP '"+id+"'", nil); e == nil || !strings.Contains(e.Error(), "already") {
		t.Fatalf("raw STOP: %v", e)
	}
	if _, e := noAuthClient.StopTask(ctx, id, nil); e == nil || !strings.Contains(e.Error(), "already") {
		t.Fatalf("wrapper STOP: %v", e)
	}
}
