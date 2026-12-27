package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// streamStore serves an empty outbox and refuses every credential.
type streamStore struct{ store.Store }

func (streamStore) RecentOutboxEvents(context.Context, int) ([]store.OutboxEventRow, error) {
	return nil, nil
}

func (streamStore) ResolveApiCredential(context.Context, string) (store.ApiCredential, error) {
	return store.ApiCredential{}, errors.New("revoked")
}

func runStream(t *testing.T, s *Server, bearer string) <-chan struct{} {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream", nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, &Principal{}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleEventsStream(httptest.NewRecorder(), req)
	}()
	return done
}

// REQ-0035 review P2-26: the stream polls at a sane rate, ends when the
// server shuts down, and ends when the caller's credential stops resolving.
func TestReviewP226EventStreamsEnd(t *testing.T) {
	if got := (&Dependencies{}).eventPollInterval(); got < 100*time.Millisecond {
		t.Fatalf("default poll interval = %v, want at least 100ms (it was 15ms)", got)
	}

	s := New(&Dependencies{Store: streamStore{}, EventPollInterval: time.Hour})
	done := runStream(t, s, "")
	time.Sleep(20 * time.Millisecond)
	s.CloseStreams()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("an open stream kept running after CloseStreams")
	}

	s = New(&Dependencies{Store: streamStore{}, EventPollInterval: 10 * time.Millisecond})
	done = runStream(t, s, "aas1.revoked-token")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a stream kept running after its credential stopped resolving")
	}
}
