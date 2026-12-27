package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/domain/positions"

	"golang.org/x/crypto/argon2"

	"github.com/CHEUKFUNGUWU/agentic-accounting-system/backend/internal/core/store"
)

// NewUUID returns a random RFC 4122 version-4 UUID string.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("app: uuid randomness unavailable: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// HashPassword produces an argon2id PHC string with the same parameters as
// argon2-cffi's PasswordHasher defaults (m=65536,t=3,p=4, 16-byte salt,
// 32-byte digest), compatible with mcproles.VerifyPHC.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	digest := argon2.IDKey([]byte(password), salt, 3, 65536, 4, 32)
	return fmt.Sprintf("$argon2id$v=19$m=65536,t=3,p=4$%s$%s",
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(digest)), nil
}

// ProvisionPrincipal is the local-operator provisioning path used by startup
// tooling and the REST fixture factory. An empty password provisions an
// agent principal; a non-empty password provisions a human principal.
func ProvisionPrincipal(ctx context.Context, st store.Store, key, name, positionID, password string, now int64) (string, error) {
	// The position must exist, and a position only a person may hold takes
	// a password (REQ-0035 review P3-17: this check was an empty block).
	if _, ok := positions.POSITIONS[positionID]; !ok {
		return "", refuse("Unknown position '" + positionID + "'.")
	}
	if humanOnlyPositions[positionID] && password == "" {
		return "", refuse("This position requires a human login.")
	}
	hash := ""
	if password != "" {
		var err error
		hash, err = HashPassword(password)
		if err != nil {
			return "", err
		}
	}
	return st.ProvisionPrincipal(ctx, store.ProvisionPrincipalCommand{
		Principal: store.Principal{
			PrincipalKey: key, DisplayName: name, PositionID: positionID,
			CreatedAt: now,
		},
		PasswordHash: hash,
		EventDetail:  "Local operator provisioning",
	})
}

// IssueFixtureCredential inserts an API credential row for an agent. The
// produced token is deterministic in fixtures; production CLI callers pass a
// random token and keep only its hash.
func IssueCredential(ctx context.Context, st store.Store, principalKey, token string, now int64, days int, newID func() string) (string, error) {
	p, err := st.PrincipalByKey(ctx, principalKey)
	if err != nil {
		return "", err
	}
	if p.IsHuman || p.Status != "ACTIVE" {
		return "", fmt.Errorf("an active agent principal is required")
	}
	if newID == nil {
		newID = NewUUID
	}
	credID := newID()
	prefix := token
	if len(prefix) > 13 {
		prefix = prefix[:13]
	}
	if err := st.InsertCredential(ctx, store.ApiCredential{
		CredentialID: credID, PrincipalID: p.PrincipalID, TokenPrefix: prefix,
		TokenHash: store.TokenDigest(token), IssuedAt: now, ExpiresAt: now + int64(days)*86400,
	}, store.AuthEvent{
		EventID: newID(), Event: "TOKEN_ISSUED", PrincipalKey: principalKey,
		CredentialID: credID, OccurredAt: now,
	}); err != nil {
		return "", err
	}
	return credID, nil
}
