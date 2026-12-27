package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// Dependencies is everything the shared tool implementations read beyond
// their arguments: the storage seam, the evidence root the attachment
// writer places files under (the reference's vouchers.attachment_root lives
// next to the ledger; the composition root passes the store adapter's
// evidence directory so BL-23's backup covers both), and the two
// environment effects the frozen reference pulls from its runtime (the
// clock and uuid4) supplied as functions so tests and fixtures stay
// deterministic. PrincipalPositions carries the durable principal→position
// overrides the reference keeps in its PRINCIPAL_POSITIONS global (filled
// from principal rows); the seeded matrix answers when it is nil.
type Dependencies struct {
	Store store.Store
	// EvidenceRoot is the attachments directory (…/attachments).
	EvidenceRoot string
	// Now returns the call's clock. Never nil in production wiring; tests
	// inject fixed clocks.
	Now func() time.Time
	// NewID generates the journal/exception/audit identifiers (uuid4).
	NewID func() string
	// PrincipalPositions is the dynamic principal→position map (may be nil).
	PrincipalPositions map[string]positions.Position
}

// now is the nil-safe clock read.
func (d *Dependencies) now() time.Time {
	if d.Now == nil {
		return time.Now().UTC()
	}
	return d.Now()
}

// newID is the nil-safe identifier generator.
func (d *Dependencies) newID() string {
	if d.NewID != nil {
		return d.NewID()
	}
	return NewUUID()
}

// positionForPrincipal resolves a voucher's preparer or reviewer position.
// The principals table is the record (REQ-0035 review P2-20): an agent made
// with aasd auth create-agent is not in the seed catalog, and resolving it
// from the catalog alone dropped its vouchers from every review queue. The
// override map comes first and the catalog is the fallback for keys with no
// row.
func (d *Dependencies) positionForPrincipal(ctx context.Context, principalKey string) (positions.Position, bool) {
	if p, ok := d.PrincipalPositions[principalKey]; ok {
		return p, true
	}
	if principalKey != "" && d.Store != nil {
		if row, err := d.Store.PrincipalByKey(ctx, principalKey); err == nil {
			if p, ok := positions.POSITIONS[row.PositionID]; ok {
				p.IsHuman = row.IsHuman
				return p, true
			}
		}
	}
	return positions.PositionForPrincipal(principalKey, nil)
}

// NewUUID generates an RFC 4122 v4 UUID (the reference's uuid4), used by
// the default NewID and by the audit rows.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("mcpserver: uuid randomness unavailable: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// DefaultEntity is the single-entity desktop default
// (mcp_roles.DEFAULT_ENTITY); the entity-bound tools use it.
const DefaultEntity = "AU-OPC-01"

// bases is mcp_roles.BASES: the declared derivation bases a voucher must
// carry.
var bases = map[string]bool{
	"TEMPLATE": true, "RECURRING": true, "MATCHED": true,
	"EXTRACTED": true, "JUDGEMENT": true, "MANUAL": true,
}

// ---------------------------------------------------------------------------
// Evidence files — vouchers.save_attachment's writer side
// ---------------------------------------------------------------------------

// safeNameRe is vouchers._SAFE_NAME: anything outside CJK/alnum/dash/dot
// collapses to "_", names truncate to 120 runes.
var safeNameRe = regexp.MustCompile(`[^0-9A-Za-z._\p{Han}-]+`)

func safeFilename(name string) string {
	base := strings.TrimSpace(filepath.Base(name))
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "attachment"
	}
	safe := safeNameRe.ReplaceAllString(base, "_")
	runes := []rune(safe)
	if len(runes) > 120 {
		safe = string(runes[:120])
	}
	return safe
}

// SaveAttachment ports vouchers.save_attachment: content-addressed evidence
// under EvidenceRoot/<entity>/<sha256[:16]>-<safe-name>, published without
// overwriting different bytes. The reference publishes with a staging file
// and an exclusive link; Go has no atomic portable link-and-replace, so the
// file is written once under an content-addressed name + read-back compare — a concurrent
// same-content upload keeps the first bytes, a DIFFERING reuse refuses
// (DOCUMENT_HASH_MISMATCH), which is the property the staging dance
// protects.
func (d *Dependencies) SaveAttachment(entityCode, filename string, content []byte, mime, uploadedBy string) (*Obj, error) {
	sum := store.TokenDigest(string(content))
	stored := sum[:16] + "-" + safeFilename(filename)
	dir := filepath.Join(d.EvidenceRoot, entityCode)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("mcpserver: evidence dir: %w", err)
	}
	target := filepath.Join(dir, stored)
	if existing, err := os.ReadFile(target); err == nil {
		if string(existing) != string(content) {
			return nil, toolerrf(CodeDocumentHashMismatch, "Existing evidence bytes differ.")
		}
	} else {
		if err := os.WriteFile(target, content, 0o644); err != nil {
			return nil, fmt.Errorf("mcpserver: evidence write: %w", err)
		}
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	return NewObj(
		"kind", "voucher_attachment",
		"name", safeFilename(filename),
		"stored_name", stored,
		"mime", mime,
		"size", len(content),
		"sha256", sum,
		"uploaded_by", uploadedBy,
		"uploaded_at", d.now().Format("2006-01-02T15:04:05Z07:00"),
	), nil
}

// DecodeArgs unmarshals one tool call's raw arguments with exact-decimal
// discipline: numbers stay json.Number, never float64.
func DecodeArgs(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &ToolError{Message: "invalid arguments: " + err.Error()}
	}
	if out == nil {
		out = map[string]json.RawMessage{}
	}
	return out, nil
}

// argString reads one argument as the reference's defaulted str parameter:
// absent or null is the default.
func argString(args map[string]json.RawMessage, key, fallback string) string {
	raw, ok := args[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return fallback
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return fallback
	}
	return s
}

// argStringList reads one optional list-of-strings argument (nil when
// absent or null — the reference's Optional[List[str]] = None).
func argStringList(args map[string]json.RawMessage, key string) ([]string, error) {
	raw, ok := args[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &ToolError{Message: "invalid argument " + key}
	}
	return out, nil
}

// argObjList reads one optional list-of-objects argument.
func argObjList(args map[string]json.RawMessage, key string) ([]map[string]json.RawMessage, error) {
	raw, ok := args[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var out []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &ToolError{Message: "invalid argument " + key}
	}
	return out, nil
}

// argObjMap reads one optional object argument.
func argObjMap(args map[string]json.RawMessage, key string) (map[string]json.RawMessage, error) {
	raw, ok := args[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &ToolError{Message: "invalid argument " + key}
	}
	return out, nil
}
