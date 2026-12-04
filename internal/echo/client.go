package echo

import "crypto/rand"

// RandomNonce returns a fresh nonce from crypto/rand.
func RandomNonce() ([NonceSize]byte, error) {
	var n [NonceSize]byte
	_, err := rand.Read(n[:])
	return n, err
}
