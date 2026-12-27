package api

// Command deduplication by a client Idempotency-Key (REQ-0035 review P2-13,
// SRC-0033). The reference keyed a command's receipt on its payload hash
// alone, so two legitimate commands with the same content became one: the
// second voucher was silently never recorded. A command is now deduplicated
// only when the client sends an Idempotency-Key header; a replay of that key
// returns the first outcome, and the same key with a different payload is
// refused. Without a key every request executes.

import (
	"net/http"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// receiptFor builds a command's receipt key. With no Idempotency-Key the
// key is unique to this request, so it never replays.
func (s *Server) receiptFor(r *http.Request, principal, entity string) store.ReceiptKey {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		return store.ReceiptKey{PrincipalKey: principal, EntityCode: entity,
			PayloadHash: sha256Hex([]byte("no-idempotency-key\n" + s.deps.newID()))}
	}
	return store.ReceiptKey{PrincipalKey: principal, EntityCode: entity,
		PayloadHash: sha256Hex([]byte("idempotency-key\n" + key))}
}

// payloadHashKey is the stored outcome's record of the payload it ran.
const payloadHashKey = "payload_hash"

// errKeyReused refuses an Idempotency-Key replayed with another payload.
func errKeyReused() *apiError {
	return errDetail(http.StatusConflict, "IDEMPOTENCY_KEY_REUSED: This Idempotency-Key was used for a different command.")
}

// checkReplay refuses a replayed outcome recorded for another payload and
// removes the payload record before the outcome is served.
func checkReplay(replayed bool, outcome map[string]any, payloadHash string) *apiError {
	recorded, _ := outcome[payloadHashKey].(string)
	delete(outcome, payloadHashKey)
	if replayed && recorded != payloadHash {
		return errKeyReused()
	}
	return nil
}

// withPayloadHash adds the payload record to an outcome before it is stored.
func withPayloadHash(outcome map[string]any, payloadHash string) map[string]any {
	out := make(map[string]any, len(outcome)+1)
	for k, v := range outcome {
		out[k] = v
	}
	out[payloadHashKey] = payloadHash
	return out
}
