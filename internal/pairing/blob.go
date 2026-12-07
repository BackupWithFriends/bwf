package pairing

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// CandidateSource says how a box learned one of its own addresses.
type CandidateSource string

const (
	SourceManual   CandidateSource = "manual"   // configured by the user; may be a DNS name
	SourceObserved CandidateSource = "observed" // seen by a rendezvous echo server
	SourcePortmap  CandidateSource = "portmap"  // mapped on the router (M3+)
	// SourceLocal is an address of one of the writer's own interfaces (or
	// the box's local_endpoint setting). It is valid only in the blobs of
	// a device link (contracts §24.5.3): a pairing's blob that carries it
	// is refused, exactly as before.
	SourceLocal CandidateSource = "local"
)

// BlobOptions say what kind of link a blob belongs to (contracts §24.5.3).
// The zero value is a pairing between two boxes.
type BlobOptions struct {
	// DeviceLink admits the candidate source "local" and the retired value
	// "revoked", which only a box and its own device exchange.
	DeviceLink bool
}

func blobOpts(opts []BlobOptions) BlobOptions {
	if len(opts) > 0 {
		return opts[0]
	}
	return BlobOptions{}
}

// Candidate is one address where the partner may reach the writer.
type Candidate struct {
	Addr   string // "ip:port", "[ipv6]:port", or "name:port" for manual
	Source CandidateSource
}

// EndpointBlob is the plaintext of an endpoint blob (contracts §5.1).
type EndpointBlob struct {
	Candidates []Candidate
	Timestamp  time.Time // encoded as Unix seconds; decoded as time.Unix(n, 0).UTC()
	Counter    uint64
	// Retired (contracts §22.7.2) is "" for an ordinary blob, or
	// RetiredUnpaired / RetiredReplaced for the final blob of a pairing
	// (or of a replaced key). A retired blob has no candidates.
	Retired string
}

// Values of EndpointBlob.Retired (contracts §22.7.2).
const (
	// RetiredUnpaired: the writer removed the pairing after its unpair.
	RetiredUnpaired = "unpaired"
	// RetiredReplaced: the writer (the friend) replaced the reader's key
	// with a new box's; this pair_id is finished.
	RetiredReplaced = "replaced"
	// RetiredRevoked (device links only, contracts §24.5.3): the box
	// revoked the device; the link is finished.
	RetiredRevoked = "revoked"
)

// wireCandidate and wireBlob are the JSON forms, in the field order of
// contracts §5.1. Pointers tell a missing field from a zero value.
type wireCandidate struct {
	Addr   *string `json:"addr"`
	Source *string `json:"source"`
}

type wireBlob struct {
	Candidates *[]wireCandidate `json:"candidates"`
	Timestamp  *int64           `json:"timestamp"`
	Counter    *uint64          `json:"counter"`
	Retired    *string          `json:"retired,omitempty"` // M7, contracts §22.7.2
}

// Validate checks the rules of contracts §5.1: at most MaxCandidates
// candidates, each valid for its source; a counter from 1 to 2^53-1; and a
// timestamp from the Unix epoch to 2^53-1 seconds. Errors wrap
// ErrInvalidMessage and name the field only.
func (b EndpointBlob) Validate() error { return b.ValidateFor(BlobOptions{}) }

// ValidateFor is Validate for a blob of the given kind of link: with
// DeviceLink, "local" candidates and the retired value "revoked" are valid
// too (contracts §24.5.3).
func (b EndpointBlob) ValidateFor(o BlobOptions) error {
	if len(b.Candidates) > MaxCandidates {
		return invalidField(whatBlob, "candidates (too many)")
	}
	for i, c := range b.Candidates {
		if err := c.validate(o); err != nil {
			return invalidField(whatBlob, fmt.Sprintf("candidates[%d].%s", i, err.Error()))
		}
	}
	if ts := b.Timestamp.Unix(); ts < 0 || ts > maxJSONInt {
		return invalidField(whatBlob, "timestamp")
	}
	if b.Counter < 1 || b.Counter > maxJSONInt {
		return invalidField(whatBlob, "counter")
	}
	switch b.Retired {
	case "":
	case RetiredUnpaired, RetiredReplaced:
		if len(b.Candidates) > 0 {
			return invalidField(whatBlob, "retired")
		}
	case RetiredRevoked:
		if !o.DeviceLink || len(b.Candidates) > 0 {
			return invalidField(whatBlob, "retired")
		}
	default:
		return invalidField(whatBlob, "retired")
	}
	return nil
}

// validate checks one candidate. The error text is only the failing field
// name ("addr" or "source"), never the value.
func (c Candidate) validate(o BlobOptions) error {
	switch c.Source {
	case SourceLocal:
		if !o.DeviceLink {
			return errors.New("source")
		}
		if !validIPCandidate(c.Addr) {
			return errors.New("addr")
		}
	case SourceObserved, SourcePortmap:
		if !validIPCandidate(c.Addr) {
			return errors.New("addr")
		}
	case SourceManual:
		if !validIPCandidate(c.Addr) && !validNameCandidate(c.Addr) {
			return errors.New("addr")
		}
	default:
		return errors.New("source")
	}
	return nil
}

// validIPCandidate accepts "ip:port" or "[ipv6]:port" with a usable unicast
// address: not unspecified, not multicast, no zone, not an IPv4-mapped IPv6
// address (the writer must unmap those), and a port other than 0.
func validIPCandidate(s string) bool {
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		return false
	}
	a := ap.Addr()
	return a.Zone() == "" && !a.IsUnspecified() && !a.IsMulticast() && !a.Is4In6() && ap.Port() != 0
}

// validNameCandidate accepts "name:port" for manual candidates: a DNS name
// as in invites (contracts §3.1; any letter case, one trailing dot allowed)
// and a port from 1 to 65535 with no leading zero. The receiver resolves
// the name (contracts §5.1).
func validNameCandidate(s string) bool {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return false
	}
	host, port := s[:i], s[i+1:]
	for j := 0; j < len(host); j++ {
		if host[j] >= 0x80 {
			return false
		}
	}
	if _, err := parsePort(port); err != nil {
		return false
	}
	return validDNSName(strings.TrimSuffix(asciiLower(host), "."))
}

// SealEndpointBlob validates b and seals it as written by the given slot.
// key must be PairKeys.SealKey(writer). opts (at most one) says whether
// the blob belongs to a device link (contracts §24.5.3).
func SealEndpointBlob(key EndpointKey, pairID PairID, writer Slot, b EndpointBlob, opts ...BlobOptions) ([]byte, error) {
	if !writer.Valid() {
		return nil, errors.New("pairing: SealEndpointBlob: invalid slot")
	}
	if err := b.ValidateFor(blobOpts(opts)); err != nil {
		return nil, err
	}
	pt, err := marshalBlob(b)
	if err != nil {
		return nil, err
	}
	return sealRandom(key, blobAD(pairID, writer), pt, MaxBlobSize)
}

// marshalBlob writes the JSON plaintext of a validated blob.
func marshalBlob(b EndpointBlob) ([]byte, error) {
	cands := make([]wireCandidate, len(b.Candidates)) // never nil: [] not null
	for i, c := range b.Candidates {
		addr, src := c.Addr, string(c.Source)
		cands[i] = wireCandidate{Addr: &addr, Source: &src}
	}
	ts := b.Timestamp.Unix()
	counter := b.Counter
	w := wireBlob{Candidates: &cands, Timestamp: &ts, Counter: &counter}
	if b.Retired != "" {
		r := b.Retired
		w.Retired = &r
	}
	pt, err := json.Marshal(w)
	if err != nil {
		return nil, errors.New("pairing: could not encode the endpoint blob")
	}
	return pt, nil
}

// OpenEndpointBlob opens a blob written by the given slot, decodes it and
// validates it. key must be PairKeys.SealKey(writer). It does not check the
// counter; call CheckCounter with the last accepted value. opts (at most
// one) says whether the blob belongs to a device link: without
// DeviceLink, "local" candidates and the retired value "revoked" are
// ErrInvalidMessage exactly as before (contracts §24.5.3).
//
// Errors: ErrTooLarge, ErrMalformed, ErrUnsupportedFormat, ErrDecrypt and
// ErrInvalidMessage (test with errors.Is).
func OpenEndpointBlob(key EndpointKey, pairID PairID, writer Slot, body []byte, opts ...BlobOptions) (EndpointBlob, error) {
	if !writer.Valid() {
		return EndpointBlob{}, errors.New("pairing: OpenEndpointBlob: invalid slot")
	}
	pt, err := openSized(key, blobAD(pairID, writer), body, MaxBlobSize, whatBlob)
	if err != nil {
		return EndpointBlob{}, err
	}
	var w wireBlob
	if err := json.Unmarshal(pt, &w); err != nil {
		return EndpointBlob{}, jsonError(whatBlob, err)
	}
	switch {
	case w.Candidates == nil || *w.Candidates == nil:
		return EndpointBlob{}, invalidField(whatBlob, "candidates (missing)")
	case w.Timestamp == nil:
		return EndpointBlob{}, invalidField(whatBlob, "timestamp (missing)")
	case w.Counter == nil:
		return EndpointBlob{}, invalidField(whatBlob, "counter (missing)")
	}
	if len(*w.Candidates) > MaxCandidates {
		return EndpointBlob{}, invalidField(whatBlob, "candidates (too many)")
	}
	b := EndpointBlob{
		Candidates: make([]Candidate, 0, len(*w.Candidates)),
		Timestamp:  time.Unix(*w.Timestamp, 0).UTC(),
		Counter:    *w.Counter,
	}
	if w.Retired != nil {
		if *w.Retired == "" {
			return EndpointBlob{}, invalidField(whatBlob, "retired")
		}
		b.Retired = *w.Retired
	}
	for i, wc := range *w.Candidates {
		if wc.Addr == nil || wc.Source == nil {
			return EndpointBlob{}, invalidField(whatBlob, fmt.Sprintf("candidates[%d] (missing addr or source)", i))
		}
		b.Candidates = append(b.Candidates, Candidate{Addr: *wc.Addr, Source: CandidateSource(*wc.Source)})
	}
	if err := b.ValidateFor(blobOpts(opts)); err != nil {
		return EndpointBlob{}, err
	}
	return b, nil
}

// ---------------------------------------------------------------------------
// Counter (contracts §5.3)

var (
	// ErrReplay means a blob's counter is lower than the last accepted one:
	// a replay or a rollback. Keep the current candidates.
	ErrReplay = errors.New("the partner's endpoint blob is older than one already accepted (replay or rollback); ignoring it")
	// ErrUnchanged means the counter equals the last accepted one: it is the
	// same blob. Use its candidates only if none are installed yet.
	ErrUnchanged = errors.New("the partner's endpoint blob has not changed")
)

// NextCounter returns the counter for our next blob:
// max(last+1, now in Unix milliseconds). Using the clock as a floor means
// that restoring an old state file does not make the partner reject our
// blobs for ever. Persist the result before publishing.
//
// A clock before 1970 counts as 0. The result is not capped; a value above
// 2^53-1 (which needs a clock some 285,000 years ahead) fails Validate.
func NextCounter(last uint64, now time.Time) uint64 {
	next := last + 1
	if ms := now.UnixMilli(); ms > 0 && uint64(ms) > next {
		next = uint64(ms)
	}
	return next
}

// CheckCounter compares a received counter with the last accepted one. It
// returns nil when got is newer, ErrUnchanged when equal and ErrReplay when
// older.
func CheckCounter(last, got uint64) error {
	switch {
	case got > last:
		return nil
	case got == last:
		return ErrUnchanged
	default:
		return ErrReplay
	}
}
