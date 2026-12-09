package web

import (
	"context"
	"crypto/x509"
	"net/http"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// fakeACME is the fake ACME directory of these tests (contracts
// §21.12.7). The fake itself is webtest.ACMECA, shared with test/e2e;
// this wrapper keeps the short names the tests below use.
type fakeACME struct {
	*webtest.ACMECA
	roots *x509.CertPool // trusts the certificates the fake issues
}

// newFakeACME starts a fake directory offering the given challenge types
// (default both).
func newFakeACME(t *testing.T, challenges ...string) *fakeACME {
	t.Helper()
	ca := webtest.NewACMECA(t, challenges...)
	return &fakeACME{ACMECA: ca, roots: ca.IssuerRoots()}
}

func (f *fakeACME) directory() string            { return f.Directory() }
func (f *fakeACME) setTarget(addr string)        { f.SetTarget(addr) }
func (f *fakeACME) setMode(m string)             { f.SetMode(m) }
func (f *fakeACME) setLifetime(d time.Duration)  { f.SetLifetime(d) }
func (f *fakeACME) counts() (orders, issued int) { return f.Counts() }
func (f *fakeACME) validations() []string        { return f.Validations() }
func (f *fakeACME) client() *http.Client         { return f.Client() }

// waitFor polls cond every 20 ms until it holds or d passes.
func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	for !cond() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
