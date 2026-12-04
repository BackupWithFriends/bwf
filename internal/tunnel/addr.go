package tunnel

import (
	"crypto/sha256"
	"net/netip"
)

// addrDomain is the domain-separation prefix for tunnel address derivation.
const addrDomain = "bwf-addr-v1"

// DeriveAddress returns the box's IPv6 unique-local tunnel address for the
// given WireGuard public key (plan §4): the byte 0xfd followed by the first
// 15 bytes of SHA-256("bwf-addr-v1" || pub).
func DeriveAddress(pub PublicKey) netip.Addr {
	h := sha256.New()
	h.Write([]byte(addrDomain))
	h.Write(pub[:])
	sum := h.Sum(nil)

	var a [16]byte
	a[0] = 0xfd
	copy(a[1:], sum[:15])
	return netip.AddrFrom16(a)
}

// DerivePrefix returns DeriveAddress(pub) as a single-address /128 prefix.
// This is the only AllowedIPs entry a peer ever gets.
func DerivePrefix(pub PublicKey) netip.Prefix {
	return netip.PrefixFrom(DeriveAddress(pub), 128)
}
