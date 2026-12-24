package mcproles

// argon2 PHC verification — the Go half of the P4 gate "aas1. Bearer
// 憑證解析與 argon2 驗證". The Python side hashes with argon2-cffi's
// PasswordHasher; its PHC strings ($argon2id$v=19$m=..,t=..,p=..$salt$hash,
// unpadded base64) must verify here, so a Python-provisioned password
// keeps working after the migration (ADR-0002 D4: golang.org/x/crypto).
// The API-key path never touches passwords; this serves the login flow's
// principal_secrets rows and pins cross-implementation compatibility.

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// ErrArgon2Mismatch is the wrong-password answer; every malformed PHC
// string is a distinct error so corruption is never confused with a wrong
// secret (fail loud on format, fail closed on match).
var (
	ErrArgon2Mismatch = errors.New("mcproles: argon2 password does not match")
	ErrArgon2Format   = errors.New("mcproles: argon2 hash is not a PHC string this system can verify")
)

// VerifyPHC verifies one password against a PHC-format argon2 hash produced
// by argon2-cffi (argon2id v=19 by default; argon2i accepted for hashes
// provisioned that way). The key length is read from the hash itself — the
// verifier follows the recorded parameters exactly, never substitutes its
// own.
func VerifyPHC(password, phc string) error {
	parts := strings.Split(phc, "$")
	// PHC form: "" , "argon2id", "v=19", "m=..,t=..,p=..", salt, digest.
	if len(parts) != 6 || parts[0] != "" {
		return fmt.Errorf("%w: wrong segment count", ErrArgon2Format)
	}
	var key func(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte
	switch parts[1] {
	case "argon2id":
		key = argon2.IDKey
	case "argon2i":
		key = argon2.Key
	default:
		return fmt.Errorf("%w: unknown type %q", ErrArgon2Format, parts[1])
	}
	if !strings.HasPrefix(parts[2], "v=") {
		return fmt.Errorf("%w: missing version", ErrArgon2Format)
	}
	version, err := strconv.Atoi(strings.TrimPrefix(parts[2], "v="))
	if err != nil {
		return fmt.Errorf("%w: bad version", ErrArgon2Format)
	}
	if version != 19 {
		return fmt.Errorf("%w: unsupported version %d", ErrArgon2Format, version)
	}
	var memory, timeCost uint32
	var threads uint8
	for _, kv := range strings.Split(parts[3], ",") {
		name, value, found := strings.Cut(kv, "=")
		if !found {
			return fmt.Errorf("%w: bad parameter %q", ErrArgon2Format, kv)
		}
		switch name {
		case "m":
			v, err := strconv.ParseUint(value, 10, 32)
			if err != nil {
				return fmt.Errorf("%w: bad m", ErrArgon2Format)
			}
			memory = uint32(v)
		case "t":
			v, err := strconv.ParseUint(value, 10, 32)
			if err != nil {
				return fmt.Errorf("%w: bad t", ErrArgon2Format)
			}
			timeCost = uint32(v)
		case "p":
			v, err := strconv.ParseUint(value, 10, 8)
			if err != nil {
				return fmt.Errorf("%w: bad p", ErrArgon2Format)
			}
			threads = uint8(v)
		default:
			return fmt.Errorf("%w: unknown parameter %q", ErrArgon2Format, name)
		}
	}
	if memory == 0 || timeCost == 0 || threads == 0 {
		return fmt.Errorf("%w: incomplete parameters", ErrArgon2Format)
	}
	// argon2-cffi encodes salt and digest as unpadded base64 (b64 without
	// padding); StdEncoding with padding stripped accepts both forms.
	decode := func(s string) ([]byte, error) {
		return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
	}
	salt, err := decode(parts[4])
	if err != nil {
		return fmt.Errorf("%w: bad salt", ErrArgon2Format)
	}
	digest, err := decode(parts[5])
	if err != nil {
		return fmt.Errorf("%w: bad digest", ErrArgon2Format)
	}
	if len(digest) < 16 {
		return fmt.Errorf("%w: digest too short", ErrArgon2Format)
	}
	computed := key([]byte(password), salt, timeCost, memory, threads, uint32(len(digest)))
	if subtle.ConstantTimeCompare(computed, digest) != 1 {
		return ErrArgon2Mismatch
	}
	return nil
}
