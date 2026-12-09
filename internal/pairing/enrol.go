package pairing

// Device enrolment (contracts §24.3, §29): the device code a box shows
// when its owner adds a device (a laptop), its key schedule, and the two
// sealed messages the box and the device exchange through a rendezvous
// mailbox.
//
// A device code is like a box invite (§3): a 256-bit secret from
// crypto/rand and the box's rendezvous, "bwfdev1:<52 base32>@host[:port]".
// The rendezvous only ever sees a mailbox id derived from the secret, and
// cannot guess the secret, so the six verification words of the two
// WireGuard keys are shown for information and need not block (§29).

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Constants of the enrolment protocol (contracts §24.3, §29). They are
// part of the protocol: both ends must use the same values.
const (
	// DeviceCodePrefix starts every device code.
	DeviceCodePrefix = "bwfdev1:"
	// DeviceCodeSecretSize is the length of a device code's secret.
	DeviceCodeSecretSize = 32

	infoEnrolRoot   = "bwf-enrol-root-v2"
	infoEnrolMailbx = "bwf-enrol-mailbox-id-v1"
	infoEnrolKey    = "bwf-enrol-key-v1"
	infoDevice      = "bwf-device-v1"

	labelEnrol = "bwf-enrol-msg" // 13 bytes; keeps enrolment messages apart
	whatEnrol  = "client connection message"

	// Roles named in enrolment messages.
	EnrolRoleBox    = "box"
	EnrolRoleDevice = "device"
	// EnrolKind is the "kind" of every enrolment message.
	EnrolKind = "enrol"

	// deviceCodeSecretChars is the length of the encoded secret: 32 bytes
	// give 52 characters, the last holding 1 data bit and 4 zero bits.
	deviceCodeSecretChars = 52
)

// EnrolProtoVersions lists the enrolment protocol versions this build
// supports (contracts §24.3.4). Version 1 fixes the key schedule (§29),
// the messages and the device-link control routes. Treat it as read-only.
var EnrolProtoVersions = []int{1}

// Errors of ParseDeviceCode. None ever contains the secret part of the
// input.
var (
	// ErrNotDeviceCode: the text is not a connection code.
	ErrNotDeviceCode = errors.New("this is not a connection code; it should start with bwfdev1:")
	// ErrInvalidDeviceCode: the text starts like a device code but is
	// damaged. Errors that wrap it add a fixed reason.
	ErrInvalidDeviceCode = errors.New("this connection code is not valid; check that it was copied completely")
	// ErrOldDeviceCode: a 10-character code of an older bwf.
	ErrOldDeviceCode = errors.New("this is a connection code from an older version of bwf; update bwf on the server, then make a new code there")
	// ErrIsInvite: the text is a pairing invite (bwf1:...), not a device code.
	ErrIsInvite = errors.New("this is an invite for pairing two servers, not a connection code. Enter it on a server (bwf accept), or ask your server for a connection code (Clients, Add a client)")
)

// DeviceCodeVersionError is returned for a device code with another
// format number, for example "bwfdev2:".
type DeviceCodeVersionError struct{ Got int }

func (e *DeviceCodeVersionError) Error() string {
	who := "this computer"
	if e.Got < 1 {
		who = "the server that made the code"
	}
	return fmt.Sprintf("this connection code uses format %d, but this version of bwf understands format 1; update bwf on %s", e.Got, who)
}

func invalidDeviceCode(reason string) error {
	return fmt.Errorf("%w (%s)", ErrInvalidDeviceCode, reason)
}

// DeviceCodeSecret is a device code's secret (contracts §0.3).
type DeviceCodeSecret [DeviceCodeSecretSize]byte

const (
	redactedDeviceCodeSecret = "(connection code secret)"
	redactedEnrolRoot        = "(connection root)"
)

// IsZero reports whether s is unset.
func (s DeviceCodeSecret) IsZero() bool { return s == DeviceCodeSecret{} }

// String returns a fixed placeholder.
func (s DeviceCodeSecret) String() string { return redactedDeviceCodeSecret }

// Format implements fmt.Formatter so that every verb prints the placeholder.
func (s DeviceCodeSecret) Format(f fmt.State, verb rune) { io.WriteString(f, redactedDeviceCodeSecret) }

// LogValue implements slog.LogValuer with the placeholder.
func (s DeviceCodeSecret) LogValue() slog.Value { return slog.StringValue(redactedDeviceCodeSecret) }

// MarshalText implements encoding.TextMarshaler with the placeholder.
func (s DeviceCodeSecret) MarshalText() ([]byte, error) { return []byte(redactedDeviceCodeSecret), nil }

// DeviceCode is a parsed device code (contracts §29):
//
//	bwfdev1:<52 base32 characters>@host[:port]
//
// It follows the redaction pattern of Invite: String, Format, LogValue and
// MarshalText print "bwfdev1:(secret)@host[:port]"; only SecretString
// returns the real string.
type DeviceCode struct {
	Secret DeviceCodeSecret
	Host   string // lowercase, no brackets, no trailing dot
	Port   uint16 // 443 when the string had no port
}

// NewDeviceCode makes a device code with a fresh random secret for the
// given rendezvous host and port (validated as in invites, §3.1).
func NewDeviceCode(host string, port uint16) (DeviceCode, error) {
	h, err := normalizeHost(asciiLower(host))
	if err != nil {
		return DeviceCode{}, fmt.Errorf("pairing: cannot make a connection code for meeting point host %q: not a valid DNS name or IP address", host)
	}
	if port == 0 {
		return DeviceCode{}, errors.New("pairing: cannot make a connection code for meeting point port 0")
	}
	var c DeviceCode
	if _, err := rand.Read(c.Secret[:]); err != nil {
		return DeviceCode{}, fmt.Errorf("pairing: read random connection code: %w", err)
	}
	c.Host, c.Port = h, port
	return c, nil
}

// oldCodeRE is the shape of the 10-character code of earlier builds.
var oldCodeRE = regexp.MustCompile(`^[0-9a-z]{10}(@.*)?$`)

// ParseDeviceCode parses a device code (contracts §29): case, white space
// and zero-width characters are ignored anywhere; everything else is
// strict, as for invites (§3.2). No error contains the secret part.
func ParseDeviceCode(s string) (DeviceCode, error) {
	s = strings.Map(func(r rune) rune {
		if isInviteJunk(r) {
			return -1
		}
		return r
	}, s)
	low := asciiLower(s)
	switch {
	case strings.HasPrefix(low, InvitePrefix):
		return DeviceCode{}, ErrIsInvite
	case strings.HasPrefix(low, DeviceCodePrefix):
	case strings.HasPrefix(low, "bwfdev"):
		digits, _, ok := strings.Cut(low[len("bwfdev"):], ":")
		if ok && isDecimal(digits) && len(digits) <= 9 && (len(digits) == 1 || digits[0] != '0') {
			if n, err := strconv.Atoi(digits); err == nil {
				return DeviceCode{}, &DeviceCodeVersionError{Got: n}
			}
		}
		return DeviceCode{}, ErrNotDeviceCode
	case oldCodeRE.MatchString(strings.ReplaceAll(low, "-", "")):
		return DeviceCode{}, ErrOldDeviceCode
	default:
		return DeviceCode{}, ErrNotDeviceCode
	}
	rest := s[len(DeviceCodePrefix):]
	for i := 0; i < len(rest); i++ {
		if rest[i] >= 0x80 {
			return DeviceCode{}, invalidDeviceCode("it contains characters that do not belong in a connection code")
		}
	}
	secretPart, hostPart, ok := strings.Cut(rest, "@")
	if !ok {
		return DeviceCode{}, invalidDeviceCode("the @ before the server's meeting point is missing")
	}
	if hostPart == "" {
		return DeviceCode{}, invalidDeviceCode("the server's meeting point after @ is missing")
	}
	var c DeviceCode
	if len(secretPart) != deviceCodeSecretChars {
		return DeviceCode{}, invalidDeviceCode(fmt.Sprintf("the secret part must be %d characters long", deviceCodeSecretChars))
	}
	upper := strings.ToUpper(secretPart)
	b, err := inviteEncoding.DecodeString(upper)
	if err != nil || len(b) != DeviceCodeSecretSize || inviteEncoding.EncodeToString(b) != upper {
		return DeviceCode{}, invalidDeviceCode("the secret part is damaged")
	}
	copy(c.Secret[:], b)
	host, port, err := parseInviteHostPort(asciiLower(hostPart))
	if err != nil {
		// Its reasons never contain the input, but they speak of invites.
		return DeviceCode{}, invalidDeviceCode("the server's meeting point after @ is not valid")
	}
	c.Host, c.Port = host, port
	return c, nil
}

// HostPort returns "host[:port]" as in invites: ":443" omitted, IPv6
// bracketed.
func (c DeviceCode) HostPort() string { return Invite{Host: c.Host, Port: c.Port}.HostPort() }

// SecretString returns the canonical device code: lowercase, ":443"
// omitted.
//
// WARNING: it contains the secret. Show it to the user; never log it.
func (c DeviceCode) SecretString() string {
	return DeviceCodePrefix + strings.ToLower(inviteEncoding.EncodeToString(c.Secret[:])) + "@" + c.HostPort()
}

// IsZero reports whether c is the zero DeviceCode.
func (c DeviceCode) IsZero() bool { return c == DeviceCode{} }

// String returns the code with the secret replaced by "(secret)".
func (c DeviceCode) String() string { return DeviceCodePrefix + "(secret)@" + c.HostPort() }

// Format implements fmt.Formatter so that every verb prints String.
func (c DeviceCode) Format(f fmt.State, verb rune) { io.WriteString(f, c.String()) }

// LogValue implements slog.LogValuer with the redacted form.
func (c DeviceCode) LogValue() slog.Value { return slog.StringValue(c.String()) }

// MarshalText implements encoding.TextMarshaler with the redacted form.
func (c DeviceCode) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// EnrolRoot is the key material an enrolment's mailbox id and message key
// come from: HKDF(device code secret, "bwf-enrol-root-v2"). A secret
// (contracts §0.3). The box stores it instead of the code.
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

// DeriveEnrolRoot derives an enrolment's root from its device code's
// secret (contracts §29).
func DeriveEnrolRoot(s DeviceCodeSecret) EnrolRoot {
	var r EnrolRoot
	derive(r[:], s[:], infoEnrolRoot)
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
		return nil, errors.New("pairing: could not encode the connection message")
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
				msg:      "could not decrypt the client connection message (the connection code is wrong, or the message was altered)",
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
