package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	defaultMemoryKiB   = 64 * 1024 // 64 MiB
	defaultIterations  = 2
	defaultParallelism = 2
	defaultSaltLen     = 16
	defaultKeyLen      = 32

	// Accepted ranges when verifying a stored hash (protects against corrupted or tampered records).
	minMemoryKiB   = 8
	maxMemoryKiB   = 1 << 21 // 2 GiB
	maxIterations  = 20
	maxParallelism = 64
	maxKeyLen      = 1024
)

// Hasher hashes and verifies passwords.
type Hasher interface {
	Hash(password string) (string, error)
	// Verify reports whether password matches the encoded hash.
	Verify(password, encoded string) (bool, error)
}

// Argon2id implements Hasher with argon2id and PHC-formatted output
// ($argon2id$v=19$m=…,t=…,p=…$salt$hash). Parameters are stored with each hash, so they can be raised
// later without invalidating existing hashes.
type Argon2id struct {
	memoryKiB uint32
	time      uint32
	threads   uint8
	saltLen   int
	keyLen    uint32
}

// Argon2Option configures NewArgon2id.
type Argon2Option func(*Argon2id)

// WithMemoryKiB sets the memory cost (default 64 MiB).
func WithMemoryKiB(k uint32) Argon2Option { return func(a *Argon2id) { a.memoryKiB = k } }

// WithIterations sets the time cost (default 2).
func WithIterations(t uint32) Argon2Option { return func(a *Argon2id) { a.time = t } }

// WithParallelism sets the number of lanes (default 2).
func WithParallelism(p uint8) Argon2Option { return func(a *Argon2id) { a.threads = p } }

// NewArgon2id returns a hasher with defaults in line with current OWASP guidance (at least
// 19 MiB / t=2 / p=1), chosen somewhat stronger.
func NewArgon2id(opts ...Argon2Option) *Argon2id {
	a := &Argon2id{
		memoryKiB: defaultMemoryKiB, time: defaultIterations, threads: defaultParallelism,
		saltLen: defaultSaltLen, keyLen: defaultKeyLen,
	}
	for _, o := range opts {
		o(a)
	}
	return a
}

func (a *Argon2id) Hash(password string) (string, error) {
	salt := make([]byte, a.saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, a.time, a.memoryKiB, a.threads, a.keyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, a.memoryKiB, a.time, a.threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

var errBadHash = errors.New("auth: malformed password hash")

func (a *Argon2id) Verify(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$") // "", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return false, errBadHash
	}
	var m, t, p uint64
	for kv := range strings.SplitSeq(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		n, err := strconv.ParseUint(v, 10, 32)
		if !ok || err != nil {
			return false, errBadHash
		}
		switch k {
		case "m":
			m = n
		case "t":
			t = n
		case "p":
			p = n
		default:
			return false, errBadHash
		}
	}
	// Bounds protect against absurd parameters in a corrupted or tampered record.
	if m < minMemoryKiB || m > maxMemoryKiB || t < 1 || t > maxIterations || p < 1 || p > maxParallelism {
		return false, errBadHash
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	want, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(salt) == 0 || len(want) == 0 || len(want) > maxKeyLen {
		return false, errBadHash
	}
	//nolint:gosec // G115: t, m and p are range-checked above, len(want) is limited to maxKeyLen.
	got := argon2.IDKey([]byte(password), salt, uint32(t), uint32(m), uint8(p), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
