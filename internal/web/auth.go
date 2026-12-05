package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// The admin password (contracts §20.5): one admin, no user name, hashed
// with Argon2id and stored as a PHC string.

// KDFParams are Argon2id's cost parameters.
type KDFParams struct {
	MemoryKiB uint32
	Time      uint32
	Threads   uint8
}

// DefaultKDF is RFC 9106 §4's second recommended option: 64 MiB, 3 passes,
// 4 lanes.
var DefaultKDF = KDFParams{MemoryKiB: 64 << 10, Time: 3, Threads: 4}

// Limits of a stored hash's parameters: a damaged or hand-edited state
// file must not make every sign-in allocate gigabytes.
const (
	minMemoryKiB = 8 << 10
	maxMemoryKiB = 256 << 10
	maxTime      = 10
	maxThreads   = 16
	saltLen      = 16
	keyLen       = 32
	// Password policy.
	minPasswordRunes = 12
	maxPasswordBytes = 1024
)

// hashWaitVar is how long a request waits for the hash slot (10 s; a
// variable only so that a test can shorten it).
var hashWaitVar = 10 * time.Second

const redactedHash = "(password hash)"

// PasswordHash is an Argon2id PHC string,
// $argon2id$v=19$m=65536,t=3,p=4$<salt>$<hash>. It follows contracts
// §0.3: every print, log and text-marshal path shows a placeholder; Reveal
// is the explicit accessor. There is no UnmarshalText.
type PasswordHash string

// String returns a placeholder, never the hash.
func (h PasswordHash) String() string { return redactedHash }

// Format prints the placeholder for every verb.
func (h PasswordHash) Format(f fmt.State, verb rune) { io.WriteString(f, redactedHash) }

// LogValue makes slog record the placeholder.
func (h PasswordHash) LogValue() slog.Value { return slog.StringValue(redactedHash) }

// MarshalText returns the placeholder so encoding/json never writes the
// hash.
func (h PasswordHash) MarshalText() ([]byte, error) { return []byte(redactedHash), nil }

// Reveal returns the PHC string.
//
// WARNING: this is the password hash itself. Only call it where it must be
// stored, never for logging or display.
func (h PasswordHash) Reveal() string { return string(h) }

// checkPolicy checks a new password and its repetition (contracts §20.5):
// valid UTF-8, at most 1024 bytes, at least 12 code points, not only
// whitespace, and both equal. Nothing is trimmed or normalised. The error
// never contains the password.
func checkPolicy(pw, again string) error {
	switch {
	case !utf8.ValidString(pw):
		return errors.New("the password is not valid text")
	case len(pw) > maxPasswordBytes:
		return errors.New("the password is too long (at most 1024 bytes)")
	case utf8.RuneCountInString(pw) < minPasswordRunes:
		return fmt.Errorf("the password must be at least %d characters long", minPasswordRunes)
	case strings.TrimFunc(pw, unicode.IsSpace) == "":
		return errors.New("the password must not be only spaces")
	case subtle.ConstantTimeCompare([]byte(pw), []byte(again)) != 1:
		return errors.New("the two passwords are not the same")
	}
	return nil
}

// HashPassword checks the policy and hashes pw (p nil: DefaultKDF). The
// daemon uses it for "bwf web password" while the UI is off.
func HashPassword(pw string, p *KDFParams) (PasswordHash, error) {
	if err := checkPolicy(pw, pw); err != nil {
		return "", err
	}
	kp := DefaultKDF
	if p != nil {
		kp = *p
	}
	return hashWith(pw, kp)
}

// hashWith hashes pw with a new random salt.
func hashWith(pw string, p KDFParams) (PasswordHash, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("web: random salt: %w", err)
	}
	key := argon2.IDKey([]byte(pw), salt, p.Time, p.MemoryKiB, p.Threads, keyLen)
	b64 := base64.RawStdEncoding
	return PasswordHash(fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.MemoryKiB, p.Time, p.Threads, b64.EncodeToString(salt), b64.EncodeToString(key))), nil
}

// phc is a parsed PHC string.
type phc struct {
	params KDFParams
	salt   []byte
	key    []byte
}

// errDamagedHash means the stored hash does not parse or has parameters
// out of range; verification refuses it as a wrong password.
var errDamagedHash = errors.New("the stored admin password hash is damaged")

// parsePHC parses and range-checks an Argon2id PHC string. Parameters
// equal to own (the server's configured ones, which tests make cheap) are
// always accepted.
func parsePHC(h PasswordHash, own KDFParams) (phc, error) {
	parts := strings.Split(h.Reveal(), "$")
	// "", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return phc{}, errDamagedHash
	}
	var out phc
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return phc{}, errDamagedHash
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return phc{}, errDamagedHash
		}
		switch k {
		case "m":
			out.params.MemoryKiB = uint32(n)
		case "t":
			out.params.Time = uint32(n)
		case "p":
			if n > 255 {
				return phc{}, errDamagedHash
			}
			out.params.Threads = uint8(n)
		default:
			return phc{}, errDamagedHash
		}
	}
	p := out.params
	if p != own && (p.MemoryKiB < minMemoryKiB || p.MemoryKiB > maxMemoryKiB || p.Time < 1 || p.Time > maxTime ||
		p.Threads < 1 || p.Threads > maxThreads) {
		return phc{}, errDamagedHash
	}
	var err error
	if out.salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil || len(out.salt) < 8 {
		return phc{}, errDamagedHash
	}
	if out.key, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil || len(out.key) < 16 || len(out.key) > 64 {
		return phc{}, errDamagedHash
	}
	return out, nil
}

// acquireHash takes the one hash slot (two attempts never hold 128 MiB at
// once on a small box), waiting at most hashWaitVar.
func (s *Server) acquireHash(ctx context.Context) (func(), error) {
	t := time.NewTimer(hashWaitVar)
	defer t.Stop()
	select {
	case s.hashSem <- struct{}{}:
		return func() { <-s.hashSem }, nil
	case <-t.C:
		return nil, errBusy
	case <-ctx.Done():
		return nil, errBusy
	}
}

// hash hashes a new password with the server's parameters, in the slot.
func (s *Server) hash(ctx context.Context, pw string) (PasswordHash, error) {
	release, err := s.acquireHash(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	s.hashCount.Add(1)
	return hashWith(pw, s.kdf)
}

// checkPassword verifies pw against the stored hash, in the slot. A hash
// made with other parameters than the server's is replaced by a new one
// after a successful check (one state write). errBusy means the slot
// stayed taken.
func (s *Server) checkPassword(ctx context.Context, pw string) (bool, error) {
	stored := s.admin.Admin().PasswordHash
	if stored == "" {
		return false, nil
	}
	parsed, err := parsePHC(stored, s.kdf)
	if err != nil {
		if !s.damagedLogged.Swap(true) {
			s.log.Error("web UI: the stored admin password hash is damaged; set a new password with: bwf web password")
		}
		return false, nil
	}
	release, err := s.acquireHash(ctx)
	if err != nil {
		return false, err
	}
	s.hashCount.Add(1)
	got := argon2.IDKey([]byte(pw), parsed.salt, parsed.params.Time, parsed.params.MemoryKiB, parsed.params.Threads, uint32(len(parsed.key)))
	ok := subtle.ConstantTimeCompare(got, parsed.key) == 1
	var rehash PasswordHash
	if ok && (parsed.params != s.kdf || len(parsed.key) != keyLen) {
		s.hashCount.Add(1)
		rehash, _ = hashWith(pw, s.kdf)
	}
	release()
	if rehash != "" {
		_ = s.admin.UpdateAdmin(func(a *AdminRecord) error {
			if a.PasswordHash == stored { // not changed meanwhile
				a.PasswordHash = rehash
			}
			return nil
		})
	}
	return ok, nil
}
