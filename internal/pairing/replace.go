package pairing

import "github.com/backupwithfriends/bwf/internal/tunnel"

// replaceProofLabel starts every replace transcript (contracts §22.4.3).
const replaceProofLabel = "bwf-replace-proof-v1"

// ReplaceTranscriptSize is the length of a replace transcript: the
// 20-byte label, a zero byte and five 32-byte fields.
const ReplaceTranscriptSize = len(replaceProofLabel) + 1 + 5*32

// ReplaceTranscript is the message a replacement box signs with its
// recovery identity, and the friend verifies (contracts §22.4.3):
//
//	"bwf-replace-proof-v1" || 0x00 || mailbox_id || inviter wg_public_key ||
//	key_share_a || acceptor wg_public_key || key_share_b      (181 bytes)
//
// It binds the proof to one mailbox (one invite), to both key shares (a
// man in the middle who swaps one to learn the pair secret breaks the
// signature) and to the new box's WireGuard key (the friend installs
// exactly the key that was signed for). The transcript holds the mailbox
// id, a bearer name: it is never logged or stored.
func ReplaceTranscript(mailbox MailboxID, inviter tunnel.PublicKey, shareA KeyShare, acceptor tunnel.PublicKey, shareB KeyShare) []byte {
	out := make([]byte, 0, ReplaceTranscriptSize)
	out = append(out, replaceProofLabel...)
	out = append(out, 0)
	out = append(out, mailbox[:]...)
	out = append(out, inviter[:]...)
	out = append(out, shareA[:]...)
	out = append(out, acceptor[:]...)
	out = append(out, shareB[:]...)
	return out
}
