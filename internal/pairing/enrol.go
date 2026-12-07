package pairing

// Device enrolment (contracts §24.3): the short code a box shows when its
// owner adds a device (a laptop), its key schedule, and the two sealed
// messages the box and the device exchange through a rendezvous mailbox.
//
// The code is 50 random bits. It is stretched with Argon2id before any key
// is derived, so that a rendezvous operator who sees the mailbox id and the
// sealed slot a must pay one Argon2id evaluation (64 MiB) per guess. Both
// users then compare the six verification words of the two WireGuard keys
// (VerificationPhrase), which is what actually binds the device to the box.

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"

	"golang.org/x/crypto/argon2"

	"github.com/bwf/bwf/internal/tunnel"
)

// Constants of the enrolment protocol (contracts §24.3, §24.18). They are
// part of the protocol: both ends must use the same values.
const (
	// EnrolCodeChars is the length of an enrolment code, without the group
	// separator or the host part.
	EnrolCodeChars = 10
	// EnrolAlphabet is Crockford's base32 alphabet in lowercase: no i, l,
	// o or u. Character k encodes the value k.
	EnrolAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

	enrolSalt       = "bwf-enrol-salt-v1"
	infoEnrolMailbx = "bwf-enrol-mailbox-id-v1"
	infoEnrolKey    = "bwf-enrol-key-v1"
	infoDevice      = "bwf-device-v1"

	labelEnrol = "bwf-enrol-msg" // 13 bytes; keeps enrolment messages apart
	whatEnrol  = "device enrolment message"

	// Roles named in enrolment messages.
	EnrolRoleBox    = "box"
	EnrolRoleDevice = "device"
	// EnrolKind is the "kind" of every enrolment message.
	EnrolKind = "enrol"
)

// EnrolProtoVersions lists the enrolment protocol versions this build
// supports (contracts §24.3.4). Version 1 fixes the key schedule, the
// messages and the device-link control routes. Treat it as read-only.
var EnrolProtoVersions = []int{1}

// EnrolKDFParams are the Argon2id parameters that stretch an enrolment
// code. Production always uses DefaultEnrolKDF; tests may pass lighter
// parameters to both ends.
type EnrolKDFParams struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

// DefaultEnrolKDF are the protocol's Argon2id parameters (contracts
// §24.3.3): 3 passes over 64 MiB with 4 lanes, the same as the web UI's
// password hashing. The result does not depend on the number of CPUs.
var DefaultEnrolKDF = EnrolKDFParams{Time: 3, MemoryKiB: 64 * 1024, Threads: 4}

// Errors of ParseEnrolCode. Neither ever contains the input.
var (
	// ErrNotEnrolCode: the text is not a device code.
	ErrNotEnrolCode = errors.New("this is not a device code: it has 10 letters and digits, like k7qpm-x2rta")
	// ErrIsInvite: the text is a pairing invite (bwf1:...), not a device code.
	ErrIsInvite = errors.New("this is an invite for pairing two boxes, not a device code. Enter it on a box (bwf accept), or ask your box for a device code (Devices, Add a device)")
)

// EnrolCode is an enrolment code: 10 characters of EnrolAlphabet in their
// canonical (lowercase) form. It is a secret (contracts §0.3): every
// formatting path prints a placeholder; Display and SecretString give the
// real value, for showing to the user only.
type EnrolCode [EnrolCodeChars]byte

const (
	redactedEnrolCode = "(enrolment code)"
	redactedEnrolRoot = "(enrolment root)"
)

// IsZero reports whether c is unset.
func (c EnrolCode) IsZero() bool { return c == EnrolCode{} }

// String returns a fixed placeholder.
func (c EnrolCode) String() string { return redactedEnrolCode }

// Format implements fmt.Formatter so that every verb prints the placeholder.
func (c EnrolCode) Format(f fmt.State, verb rune) { io.WriteString(f, redactedEnrolCode) }

// LogValue implements slog.LogValuer with the placeholder.
func (c EnrolCode) LogValue() slog.Value { return slog.StringValue(redactedEnrolCode) }

// MarshalText implements encoding.TextMarshaler with the placeholder.
func (c EnrolCode) MarshalText() ([]byte, error) { return []byte(redactedEnrolCode), nil }

// SecretString returns the canonical code: 10 lowercase characters, no
// separator.
//
// WARNING: it is the secret. Show it to the user; never log it.
func (c EnrolCode) SecretString() string { return string(c[:]) }

// Display returns the code as shown to the user (contracts §24.3.2): two
// groups of five joined by "-", followed by "@host[:port]" unless host is
// "" or the default rendezvous on port 443.
//
// WARNING: it contains the secret.
func (c EnrolCode) Display(host string, port uint16) string {
	s := string(c[:5]) + "-" + string(c[5:])
	if host == "" || (host == DefaultRendezvousHost && port == DefaultRendezvousPort) {
		return s
	}
	if port == 0 {
		port = DefaultRendezvousPort
	}
	return s + "@" + Invite{Host: host, Port: port}.HostPort()
}

// NewEnrolCode draws 50 random bits from crypto/rand and writes them as 10
// characters, the first character most significant.
func NewEnrolCode() (EnrolCode, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return EnrolCode{}, fmt.Errorf("pairing: read random code: %w", err)
	}
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	v &= 1<<50 - 1
	var c EnrolCode
	for i := EnrolCodeChars - 1; i >= 0; i-- {
		c[i] = EnrolAlphabet[v&31]
		v >>= 5
	}
	return c, nil
}

// enrolCodeFromCanonical checks that s is exactly 10 characters of the
// alphabet and returns the code.
func enrolCodeFromCanonical(s string) (EnrolCode, bool) {
	var c EnrolCode
	if len(s) != EnrolCodeChars {
		return c, false
	}
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(EnrolAlphabet, s[i]) < 0 {
			return c, false
		}
		c[i] = s[i]
	}
	return c, true
}

// ParseEnrolCode parses what the user typed (contracts §24.3.2). It removes
// white space, "-" and zero-width characters anywhere; splits at the first
// "@" (the host part, grammar as in invites); lowercases the code part;
// maps i and l to 1 and o to 0; and then needs exactly 10 characters of the
// alphabet. host is "" (and port 0) when the code names no host: the
// default rendezvous. No error ever contains the input.
func ParseEnrolCode(s string) (EnrolCode, string, uint16, error) {
	s = strings.Map(func(r rune) rune {
		if isInviteJunk(r) || r == '-' {
			return -1
		}
		return r
	}, s)
	if len(s) >= len(InvitePrefix) && asciiLower(s[:len(InvitePrefix)]) == InvitePrefix {
		return EnrolCode{}, "", 0, ErrIsInvite
	}
	codePart, hostPart, hasHost := strings.Cut(s, "@")
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return EnrolCode{}, "", 0, ErrNotEnrolCode
		}
	}
	codePart = strings.Map(func(r rune) rune {
		switch r {
		case 'i', 'l':
			return '1'
		case 'o':
			return '0'
		}
		return r
	}, asciiLower(codePart))
	c, ok := enrolCodeFromCanonical(codePart)
	if !ok {
		return EnrolCode{}, "", 0, ErrNotEnrolCode
	}
	if !hasHost {
		return c, "", 0, nil
	}
	if hostPart == "" {
		return EnrolCode{}, "", 0, fmt.Errorf("%w (the box's rendezvous after @ is missing)", ErrNotEnrolCode)
	}
	host, port, err := parseInviteHostPort(asciiLower(hostPart))
	if err != nil {
		// parseInviteHostPort's errors name a reason, never the input.
		return EnrolCode{}, "", 0, fmt.Errorf("%w (the rendezvous after @ is not valid)", ErrNotEnrolCode)
	}
	return c, host, port, nil
}

// EnrolRoot is the Argon2id output of an enrolment code: the key material
// the mailbox id and the message key come from. A secret (contracts §0.3).
type EnrolRoot [32]byte

// IsZero reports whether r is unset.
func (r EnrolRoot) IsZero() bool { return r == EnrolRoot{} }

// String returns a fixed placeholder.
func (r EnrolRoot) String() string { return redactedEnrolRoot }

// Format implements fmt.Formatter so that every verb prints the placeholder.
func (r EnrolRoot) Format(f fmt.State, verb rune) { io.WriteString(f, redactedEnrolRoot) }

// LogValue implements slog.LogValuer with the placeholder.
func (r EnrolRoot) LogValue() slog.Value { return slog.StringValue(redactedEnrolRoot) }

// MarshalText implements encoding.TextMarshaler with the placeholder.
func (r EnrolRoot) MarshalText() ([]byte, error) { return []byte(redactedEnrolRoot), nil }

// StretchEnrolCode returns Argon2id(canonical code, salt
// "bwf-enrol-salt-v1") with the given parameters (contracts §24.3.3). It
// takes 0.1 to 1 s with DefaultEnrolKDF: call it outside every lock.
func StretchEnrolCode(c EnrolCode, p EnrolKDFParams) EnrolRoot {
	var r EnrolRoot
	out := argon2.IDKey(c[:], []byte(enrolSalt), p.Time, p.MemoryKiB, p.Threads, uint32(len(r)))
	copy(r[:], out)
	return r
}

// DeriveEnrolKeys derives the rendezvous mailbox id and the message key of
// an enrolment from its root (contracts §24.3.3).
func DeriveEnrolKeys(r EnrolRoot) (MailboxID, PairingKey) {
	var id MailboxID
	var key PairingKey
	derive(id[:], r[:], infoEnrolMailbx)
	derive(key[:], r[:], infoEnrolKey)
	return id, key
}

// DeriveDeviceSecret computes a device link's root secret (contracts
// §24.3.3): HKDF(X25519(own, other) || key_share_a || key_share_b,
// "bwf-device-v1"). It is used exactly like a pair secret
// (DerivePairKeys), but its info differs from "bwf-pair-v1", so a device
// link and a pairing never share a key. The box is slot a.
func DeriveDeviceSecret(own SecretShare, ownSlot Slot, other KeyShare) (PairSecret, error) {
	if !ownSlot.Valid() {
		return PairSecret{}, errors.New("pairing: DeriveDeviceSecret: invalid slot")
	}
	priv, err := ecdh.X25519().NewPrivateKey(own[:])
	if err != nil {
		return PairSecret{}, errors.New("pairing: invalid secret share")
	}
	pub, err := ecdh.X25519().NewPublicKey(other[:])
	if err != nil {
		return PairSecret{}, invalidField(whatEnrol, "key_share")
	}
	dh, err := priv.ECDH(pub)
	if err != nil {
		return PairSecret{}, invalidField(whatEnrol, "key_share")
	}
	shareA, shareB := own.KeyShare(), other
	if ownSlot == SlotB {
		shareA, shareB = other, own.KeyShare()
	}
	ikm := make([]byte, 0, 96)
	ikm = append(ikm, dh...)
	ikm = append(ikm, shareA[:]...)
	ikm = append(ikm, shareB[:]...)
	var ds PairSecret
	derive(ds[:], ikm, infoDevice)
	return ds, nil
}

// EnrolMessage is the plaintext of an enrolment message (contracts
// §24.3.4). Slot a is written by the box, slot b by the device. Nothing in
// it is secret.
type EnrolMessage struct {
	Role          string // EnrolRoleBox in slot a, EnrolRoleDevice in slot b
	PublicKey     tunnel.PublicKey
	DisplayName   string // slot a only: the box's display name
	DeviceName    string // slot a only: the name the box gave the device
	ProtoVersions []int
	KeyShare      KeyShare
	Software      string
	OS            string // slot b only: runtime.GOOS
	Arch          string // slot b only: runtime.GOARCH
}

type wireEnrolMessage struct {
	Kind          *string `json:"kind"`
	Role          *string `json:"role"`
	WGPublicKey   *string `json:"wg_public_key"`
	DisplayName   *string `json:"display_name,omitempty"`
	DeviceName    *string `json:"device_name,omitempty"`
	ProtoVersions []int   `json:"proto_versions"`
	KeyShare      *string `json:"key_share"`
	Software      *string `json:"software"`
	OS            *string `json:"os,omitempty"`
	Arch          *string `json:"arch,omitempty"`
}

var osArchRE = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)

// validate checks the rules of contracts §24.3.4 for the given slot.
func (m EnrolMessage) validate(slot Slot) error {
	wantRole := EnrolRoleBox
	if slot == SlotB {
		wantRole = EnrolRoleDevice
	}
	if m.Role != wantRole {
		return invalidField(whatEnrol, "role")
	}
	if m.PublicKey.IsZero() {
		return invalidField(whatEnrol, "wg_public_key")
	}
	if len(m.ProtoVersions) < 1 || len(m.ProtoVersions) > maxProtoVersions {
		return invalidField(whatEnrol, "proto_versions")
	}
	for _, v := range m.ProtoVersions {
		if v < 1 || v > 65535 {
			return invalidField(whatEnrol, "proto_versions")
		}
	}
	if m.KeyShare.IsZero() {
		return invalidField(whatEnrol, "key_share")
	}
	if !validSoftware(m.Software) {
		return invalidField(whatEnrol, "software")
	}
	if slot == SlotA {
		if !ValidDisplayName(m.DisplayName) {
			return invalidField(whatEnrol, "display_name")
		}
		if !ValidDisplayName(m.DeviceName) {
			return invalidField(whatEnrol, "device_name")
		}
		if m.OS != "" {
			return invalidField(whatEnrol, "os")
		}
		if m.Arch != "" {
			return invalidField(whatEnrol, "arch")
		}
	} else {
		if m.DisplayName != "" {
			return invalidField(whatEnrol, "display_name")
		}
		if m.DeviceName != "" {
			return invalidField(whatEnrol, "device_name")
		}
		if !osArchRE.MatchString(m.OS) {
			return invalidField(whatEnrol, "os")
		}
		if !osArchRE.MatchString(m.Arch) {
			return invalidField(whatEnrol, "arch")
		}
	}
	return nil
}

// enrolAD is the 48-byte associated data of an enrolment message written
// to the given slot of the given mailbox (contracts §24.3.4).
func enrolAD(mailbox MailboxID, slot Slot) []byte {
	return buildAD(labelEnrol, slot, mailbox)
}

// SealEnrolMessage validates m for the slot and seals it with the
// enrolment key (contracts §24.3.4).
func SealEnrolMessage(key PairingKey, mailbox MailboxID, slot Slot, m EnrolMessage) ([]byte, error) {
	if !slot.Valid() {
		return nil, errors.New("pairing: SealEnrolMessage: invalid slot")
	}
	m.DisplayName = strings.TrimSpace(m.DisplayName)
	m.DeviceName = strings.TrimSpace(m.DeviceName)
	if err := m.validate(slot); err != nil {
		return nil, err
	}
	kind, role, pub, share, sw := EnrolKind, m.Role, m.PublicKey.String(), m.KeyShare.String(), m.Software
	w := wireEnrolMessage{
		Kind: &kind, Role: &role, WGPublicKey: &pub,
		ProtoVersions: m.ProtoVersions, KeyShare: &share, Software: &sw,
	}
	if slot == SlotA {
		w.DisplayName, w.DeviceName = &m.DisplayName, &m.DeviceName
	} else {
		w.OS, w.Arch = &m.OS, &m.Arch
	}
	pt, err := json.Marshal(w)
	if err != nil {
		return nil, errors.New("pairing: could not encode the enrolment message")
	}
	return sealRandom(key, enrolAD(mailbox, slot), pt, MaxMessageSize)
}

// OpenEnrolMessage opens, decodes and validates an enrolment message read
// from the given slot. Unknown JSON fields are ignored. Errors are those of
// OpenMessage (test with errors.Is); ErrDecrypt's text speaks of a device
// code.
func OpenEnrolMessage(key PairingKey, mailbox MailboxID, slot Slot, body []byte) (EnrolMessage, error) {
	if !slot.Valid() {
		return EnrolMessage{}, errors.New("pairing: OpenEnrolMessage: invalid slot")
	}
	pt, err := openSized(key, enrolAD(mailbox, slot), body, MaxMessageSize, whatEnrol)
	if err != nil {
		if errors.Is(err, ErrDecrypt) {
			return EnrolMessage{}, &wrappedError{
				msg:      "could not decrypt the device enrolment message (the device code is wrong, or the message was altered)",
				sentinel: ErrDecrypt,
			}
		}
		return EnrolMessage{}, err
	}
	var w wireEnrolMessage
	if err := json.Unmarshal(pt, &w); err != nil {
		return EnrolMessage{}, jsonError(whatEnrol, err)
	}
	missing := func(f string) error { return invalidField(whatEnrol, f+" (missing)") }
	switch {
	case w.Kind == nil:
		return EnrolMessage{}, missing("kind")
	case w.Role == nil:
		return EnrolMessage{}, missing("role")
	case w.WGPublicKey == nil:
		return EnrolMessage{}, missing("wg_public_key")
	case w.ProtoVersions == nil:
		return EnrolMessage{}, missing("proto_versions")
	case w.KeyShare == nil:
		return EnrolMessage{}, missing("key_share")
	case w.Software == nil:
		return EnrolMessage{}, missing("software")
	}
	if *w.Kind != EnrolKind {
		return EnrolMessage{}, invalidField(whatEnrol, "kind")
	}
	if slot == SlotA {
		if w.DisplayName == nil {
			return EnrolMessage{}, missing("display_name")
		}
		if w.DeviceName == nil {
			return EnrolMessage{}, missing("device_name")
		}
		if w.OS != nil {
			return EnrolMessage{}, invalidField(whatEnrol, "os")
		}
		if w.Arch != nil {
			return EnrolMessage{}, invalidField(whatEnrol, "arch")
		}
	} else {
		if w.OS == nil {
			return EnrolMessage{}, missing("os")
		}
		if w.Arch == nil {
			return EnrolMessage{}, missing("arch")
		}
		if w.DisplayName != nil {
			return EnrolMessage{}, invalidField(whatEnrol, "display_name")
		}
		if w.DeviceName != nil {
			return EnrolMessage{}, invalidField(whatEnrol, "device_name")
		}
	}
	pub, err := tunnel.ParsePublicKey(*w.WGPublicKey)
	if err != nil {
		return EnrolMessage{}, invalidField(whatEnrol, "wg_public_key")
	}
	share, err := ParseKeyShare(*w.KeyShare)
	if err != nil {
		return EnrolMessage{}, invalidField(whatEnrol, "key_share")
	}
	m := EnrolMessage{
		Role:          *w.Role,
		PublicKey:     pub,
		ProtoVersions: w.ProtoVersions,
		KeyShare:      share,
		Software:      *w.Software,
	}
	if w.DisplayName != nil {
		m.DisplayName = strings.TrimSpace(*w.DisplayName)
	}
	if w.DeviceName != nil {
		m.DeviceName = strings.TrimSpace(*w.DeviceName)
	}
	if w.OS != nil {
		m.OS = *w.OS
	}
	if w.Arch != nil {
		m.Arch = *w.Arch
	}
	if err := m.validate(slot); err != nil {
		return EnrolMessage{}, err
	}
	return m, nil
}

// EnrolCodeHostPort is a helper for callers that store a rendezvous: it
// returns "host[:port]" as in invites (":443" omitted, IPv6 bracketed).
func EnrolCodeHostPort(host string, port uint16) string {
	if host == "" {
		return ""
	}
	if port == 0 {
		port = DefaultRendezvousPort
	}
	return Invite{Host: host, Port: port}.HostPort()
}
