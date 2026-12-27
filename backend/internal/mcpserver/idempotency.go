package mcpserver

// Idempotent MCP writes (REQ-0035 review P2-19). An agent that retries
// create_voucher, reverse_voucher or raise_exception after a lost answer
// used to create a second draft or exception. A write tool now takes an
// optional idempotency_key argument, the MCP form of the REST Idempotency-Key
// header (P2-13, SRC-0033): the same key with the same arguments returns the
// first call's answer and writes nothing, and the same key with other
// arguments is refused. Without a key every call executes.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// IdempotencyKeyArg is the optional argument every idempotent write takes.
const IdempotencyKeyArg = "idempotency_key"

// CodeIdempotencyKeyReused refuses a key replayed with other arguments.
const CodeIdempotencyKeyReused = "IDEMPOTENCY_KEY_REUSED"

// toolReceipt is one keyed call's receipt key and the hash of the
// arguments it ran with.
type toolReceipt struct {
	key         store.ReceiptKey
	payloadHash string
}

// toolReceiptFor returns the receipt of a keyed call, or nil when the call
// sent no idempotency_key.
func toolReceiptFor(sess Session, tool, entity string, args map[string]json.RawMessage) *toolReceipt {
	key := strings.TrimSpace(argString(args, IdempotencyKeyArg, ""))
	if key == "" {
		return nil
	}
	return &toolReceipt{
		key: store.ReceiptKey{PrincipalKey: sess.PrincipalKey, EntityCode: entity,
			PayloadHash: sha256Hex([]byte("mcp-idempotency-key\n" + tool + "\n" + key))},
		payloadHash: argsHash(args),
	}
}

// argsHash is the hash of the call's arguments without the key itself:
// sorted keys, each value compacted.
func argsHash(args map[string]json.RawMessage) string {
	names := make([]string, 0, len(args))
	for k := range args {
		if k != IdempotencyKeyArg {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	var buf bytes.Buffer
	for _, k := range names {
		buf.WriteString(k)
		buf.WriteByte('\n')
		if err := json.Compact(&buf, args[k]); err != nil {
			buf.Write(args[k])
		}
		buf.WriteByte('\n')
	}
	return sha256Hex(buf.Bytes())
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// storedToolOutcome is what a keyed call's receipt keeps.
type storedToolOutcome struct {
	PayloadHash string          `json:"payload_hash"`
	Response    json.RawMessage `json:"response"`
}

// save is the receipt the write's transaction carries; response is the
// answer the first call returns.
func (r *toolReceipt) save(response any) (*store.SaveReceipt, error) {
	resp, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}
	outcome, err := json.Marshal(storedToolOutcome{PayloadHash: r.payloadHash, Response: resp})
	if err != nil {
		return nil, err
	}
	return &store.SaveReceipt{Key: r.key, Outcome: outcome}, nil
}

// replay answers a call whose receipt already existed: the first answer,
// or a refusal when the key was first used with other arguments.
func (r *toolReceipt) replay(stored []byte) (any, error) {
	var out storedToolOutcome
	if err := json.Unmarshal(stored, &out); err != nil {
		return nil, err
	}
	if out.PayloadHash != r.payloadHash {
		return nil, toolerrf(CodeIdempotencyKeyReused, "這個 idempotency_key 已用於另一組參數。")
	}
	return out.Response, nil
}
