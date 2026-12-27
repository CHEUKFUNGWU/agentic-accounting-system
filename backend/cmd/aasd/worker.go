package main

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/orchestrator"
)

// dispatcher is the orchestrator's dispatch step.
type dispatcher interface {
	DispatchOnce(ctx context.Context) (orchestrator.DispatchReport, error)
}

// startDeliveryWorker runs outbox dispatch on a tick and whenever nudge is
// called (REQ-0035 review P2-27). A write request nudges it instead of
// dispatching inline, so its answer never waits on webhook delivery. stop
// ends the loop and waits for a dispatch already started; that dispatch
// runs on its own context, so a shutdown never records a delivery on a
// cancelled context or against a closed store. Dispatch errors are logged
// rather than dropped.
func startDeliveryWorker(d dispatcher, every time.Duration) (nudge func(), stop func()) {
	wake := make(chan struct{}, 1)
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-quit:
				return
			case <-ticker.C:
			case <-wake:
			}
			if _, err := d.DispatchOnce(context.Background()); err != nil {
				log.Printf("aasd: outbox dispatch: %v", err)
			}
		}
	}()
	var once sync.Once
	nudge = func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	stop = func() {
		once.Do(func() {
			close(quit)
			wg.Wait()
		})
	}
	return nudge, stop
}
