package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/orchestrator"
)

type slowDispatcher struct {
	started, finished atomic.Int32
	hold              time.Duration
}

func (d *slowDispatcher) DispatchOnce(ctx context.Context) (orchestrator.DispatchReport, error) {
	d.started.Add(1)
	select {
	case <-time.After(d.hold):
	case <-ctx.Done():
		return orchestrator.DispatchReport{}, ctx.Err()
	}
	d.finished.Add(1)
	return orchestrator.DispatchReport{}, nil
}

// REQ-0035 review P2-27: a nudge dispatches without waiting for the tick,
// and stop waits for the dispatch in flight, which runs to completion.
func TestReviewP227WorkerFinishesItsDispatchBeforeStopping(t *testing.T) {
	d := &slowDispatcher{hold: 200 * time.Millisecond}
	nudge, stop := startDeliveryWorker(d, time.Hour)
	nudge()
	deadline := time.Now().Add(2 * time.Second)
	for d.started.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if d.started.Load() == 0 {
		t.Fatal("a nudge did not start a dispatch")
	}
	stop()
	if d.finished.Load() != d.started.Load() {
		t.Fatalf("stop returned with a dispatch unfinished (started %d, finished %d)", d.started.Load(), d.finished.Load())
	}
	stop() // a second stop is harmless
}
