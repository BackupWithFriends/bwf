package pairing

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Kind says whether a pairing message starts a new pairing or replaces the
// keys of an existing one (contracts §3.4).
type Kind string

const (
	KindPair    Kind = "pair"
	KindReplace Kind = "replace"
)

// maxJSONInt is 2^53-1, the largest integer every JSON implementation
// represents exactly.
const maxJSONInt = 1<<53 - 1

// Limits from contracts §4.2.
const (
	maxDisplayNameRunes = 64
	maxProtoVersions    = 16
	maxSoftwareLen      = 64
)

// Message is the plaintext of a pairing message (contracts §4.2). It holds
// nothing secret: the sender keeps its SecretShare and sends only the
// public KeyShare.
type Message struct {
	Kind          Kind
	PublicKey     tunnel.PublicKey
	DisplayName   string // validated after strings.TrimSpace; sent and returned trimmed
	OfferedQuota  uint64 // bytes this side will store for the other
	ProtoVersions []int
	KeyShare      KeyShare // the sender's ephemeral X25519 public key
	Software      string
	// ReplaceProofRequired (slot a of a replace message only, contracts
	// §22.7.1): the inviter holds a recovery identity for the pairing and
	// will refuse a reply without a valid proof.
	ReplaceProofRequired bool
	// ReplaceProof (slot b of a replace message only): the Ed25519
	// signature over ReplaceTranscript made with the recovery identity
	// (exactly ReplaceProofSize bytes), or nil for none.
	ReplaceProof []byte
}

// ReplaceProofSize is the size of a replace proof: an Ed25519 signature
// (contracts §22.4.3).
const ReplaceProofSize = 64

// wireMessage is the JSON form, with the fields in the order of contracts
// §4.2. Pointers tell a missing field from a zero value. Secrets go in as
// explicit strings.
type wireMessage struct {
	Kind          *string `json:"kind"`
	WGPublicKey   *string `json:"wg_public_key"`
	DisplayName   *string `json:"display_name"`
	OfferedQuota  *uint64 `json:"offered_quota"`
	ProtoVersions []int   `json:"proto_versions"`
	KeyShare      *string `json:"key_share"`
	Software      *string `json:"software"`
	// M7 (contracts §22.7.1): optional, omitted when unset, so a pair
	// message is byte-for-byte what it was before M7.
	ReplaceProofRequired *bool   `json:"replace_proof_required,omitempty"`
	ReplaceProof         *string `json:"replace_proof,omitempty"`
}

// Validate checks the rules of contracts §4.2. SealMessage and OpenMessage
// both call it. Errors wrap ErrInvalidMessage and name the field only.
func (m Message) Validate() error {
	if m.Kind != KindPair && m.Kind != KindReplace {
		return invalidField(whatMessage, "kind")
	}
	if m.PublicKey.IsZero() {
		return invalidField(whatMessage, "wg_public_key")
	}
	if !ValidDisplayName(m.DisplayName) {
		return invalidField(whatMessage, "display_name")
	}
	if m.OfferedQuota > maxJSONInt {
		return invalidField(whatMessage, "offered_quota")
	}
	if len(m.ProtoVersions) < 1 || len(m.ProtoVersions) > maxProtoVersions {
		return invalidField(whatMessage, "proto_versions")
	}
	for _, v := range m.ProtoVersions {
		if v < 1 || v > 65535 {
			return invalidField(whatMessage, "proto_versions")
		}
	}
	// A key share of all zeros means the sender forgot to fill it in.
	// (Other low-order points are caught by DerivePairSecret.)
	if m.KeyShare.IsZero() {
		return invalidField(whatMessage, "key_share")
	}
	if !validSoftware(m.Software) {
		return invalidField(whatMessage, "software")
	}
	if (m.ReplaceProofRequired || m.ReplaceProof != nil) && m.Kind != KindReplace {
		return invalidField(whatMessage, "replace_proof")
	}
	if m.ReplaceProof != nil && len(m.ReplaceProof) != ReplaceProofSize {
		return invalidField(whatMessage, "replace_proof")
	}
	return nil
}

// validateSlot checks the slot rules of the replace fields (contracts
// §22.7.1): replace_proof_required only in slot a, replace_proof only in
// slot b. Errors name the field only, never the value.
func (m Message) validateSlot(slot Slot) error {
	if m.ReplaceProofRequired && slot != SlotA {
		return invalidField(whatMessage, "replace_proof")
	}
	if m.ReplaceProof != nil && slot != SlotB {
		return invalidField(whatMessage, "replace_proof")
	}
	return nil
}

// ValidDisplayName reports whether name is acceptable as a display name
// (contracts §4.2): after strings.TrimSpace, 1 to 64 code points of valid
// UTF-8, with no control characters and no bidirectional controls or line
// separators. The daemon can use it to check a name before pairing.
func ValidDisplayName(name string) bool {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) {
		return false
	}
	n := utf8.RuneCountInString(name)
	if n < 1 || n > maxDisplayNameRunes {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || isBidiOrSeparator(r) {
			return false
		}
	}
	return true
}

// isBidiOrSeparator reports the runes that could reorder or break the text
// around a hostile partner's name in a terminal or the web UI.
func isBidiOrSeparator(r rune) bool {
	switch {
	case r == '\u061C', r == '\u200E', r == '\u200F', r == '\u2028', r == '\u2029':
		return true
	case r >= '\u202A' && r <= '\u202E':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	}
	return false
}

// validSoftware checks 1 to 64 bytes of printable ASCII.
func validSoftware(s string) bool {
	if len(s) < 1 || len(s) > maxSoftwareLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7E {
			return false
		}
	}
	return true
}

// SealMessage validates m and seals it for the given slot of the given
// mailbox. The display name is sent trimmed.
func SealMessage(key PairingKey, mailbox MailboxID, slot Slot, m Message) ([]byte, error) {
	if !slot.Valid() {
		return nil, errors.New("pairing: SealMessage: invalid slot")
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := m.validateSlot(slot); err != nil {
		return nil, err
	}
	kind := string(m.Kind)
	pub := m.PublicKey.String()
	name := strings.TrimSpace(m.DisplayName)
	quota := m.OfferedQuota
	share := m.KeyShare.String()
	sw := m.Software
	w := wireMessage{
		Kind:          &kind,
		WGPublicKey:   &pub,
		DisplayName:   &name,
		OfferedQuota:  &quota,
		ProtoVersions: m.ProtoVersions,
		KeyShare:      &share,
		Software:      &sw,
	}
	if m.ReplaceProofRequired {
		t := true
		w.ReplaceProofRequired = &t
	}
	if m.ReplaceProof != nil {
		p := base64.StdEncoding.EncodeToString(m.ReplaceProof)
		w.ReplaceProof = &p
	}
	pt, err := json.Marshal(w)
	if err != nil {
		// Marshalling these plain types cannot fail; do not wrap err, in
		// case a future encoder error quotes a value.
		return nil, errors.New("pairing: could not encode the pairing message")
	}
	return sealRandom(key, messageAD(mailbox, slot), pt, MaxMessageSize)
}

// OpenMessage opens a pairing message read from the given slot of the given
// mailbox, decodes it and validates it. Unknown JSON fields are ignored.
//
// Errors: ErrTooLarge, ErrMalformed, ErrUnsupportedFormat, ErrDecrypt
// (wrong invite, wrong slot, wrong mailbox or altered data) and
// ErrInvalidMessage (test with errors.Is).
func OpenMessage(key PairingKey, mailbox MailboxID, slot Slot, body []byte) (Message, error) {
	if !slot.Valid() {
		return Message{}, errors.New("pairing: OpenMessage: invalid slot")
	}
	pt, err := openSized(key, messageAD(mailbox, slot), body, MaxMessageSize, whatMessage)
	if err != nil {
		return Message{}, err
	}
	var w wireMessage
	if err := json.Unmarshal(pt, &w); err != nil {
		return Message{}, jsonError(whatMessage, err)
	}
	var m Message
	switch {
	case w.Kind == nil:
		return Message{}, invalidField(whatMessage, "kind (missing)")
	case w.WGPublicKey == nil:
		return Message{}, invalidField(whatMessage, "wg_public_key (missing)")
	case w.DisplayName == nil:
		return Message{}, invalidField(whatMessage, "display_name (missing)")
	case w.OfferedQuota == nil:
		return Message{}, invalidField(whatMessage, "offered_quota (missing)")
	case w.ProtoVersions == nil:
		return Message{}, invalidField(whatMessage, "proto_versions (missing)")
	case w.KeyShare == nil:
		return Message{}, invalidField(whatMessage, "key_share (missing)")
	case w.Software == nil:
		return Message{}, invalidField(whatMessage, "software (missing)")
	}
	m.Kind = Kind(*w.Kind)
	pub, err := tunnel.ParsePublicKey(*w.WGPublicKey)
	if err != nil {
		// Do not wrap err: tunnel's message quotes the input.
		return Message{}, invalidField(whatMessage, "wg_public_key")
	}
	m.PublicKey = pub
	m.DisplayName = strings.TrimSpace(*w.DisplayName)
	m.OfferedQuota = *w.OfferedQuota
	m.ProtoVersions = w.ProtoVersions
	share, err := ParseKeyShare(*w.KeyShare)
	if err != nil {
		return Message{}, invalidField(whatMessage, "key_share")
	}
	m.KeyShare = share
	m.Software = *w.Software
	if w.ReplaceProofRequired != nil {
		m.ReplaceProofRequired = *w.ReplaceProofRequired
	}
	if w.ReplaceProof != nil {
		// Never wrap the decoder's error: it could quote the input.
		proof, err := base64.StdEncoding.DecodeString(*w.ReplaceProof)
		if err != nil || len(proof) != ReplaceProofSize {
			return Message{}, invalidField(whatMessage, "replace_proof")
		}
		m.ReplaceProof = proof
	}
	if err := m.Validate(); err != nil {
		return Message{}, err
	}
	if err := m.validateSlot(slot); err != nil {
		return Message{}, err
	}
	return m, nil
}

// jsonError turns an encoding/json error into one that wraps
// ErrInvalidMessage and names at most the field. encoding/json errors can
// quote parts of the input, so they are never passed through.
func jsonError(what string, err error) error {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) && te.Field != "" {
		return invalidField(what, te.Field)
	}
	return &wrappedError{msg: "invalid " + what + ": not a valid JSON object", sentinel: ErrInvalidMessage}
}
