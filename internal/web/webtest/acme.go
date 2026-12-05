package webtest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The challenge types (the same strings as web.ACMEChallengeTLSALPN and
// web.ACMEChallengeHTTP; this package must not import internal/web, whose
// own tests use it).
const (
	ChallengeTLSALPN = "tls-alpn-01"
	ChallengeHTTP    = "http-01"
)

// The modes of SetMode.
const (
	ACMEModeOK     = "ok"     // issue
	ACMEModeRefuse = "refuse" // refuse every new order (403)
	ACMEModeHang   = "hang"   // hold every new order until the test ends
)

// ACMECA is a fake ACME directory (contracts §21.12.7): the RFC 8555
// subset autocert uses, over HTTPS (httptest.NewTLSServer), with its own
// test CA. JWS bodies are decoded but not verified. It validates like a
// CA: TLS-ALPN-01 by dialling the target with SNI = the name and ALPN
// "acme-tls/1" and checking the id-pe-acmeIdentifier extension against
// the SHA-256 of the key authorization; HTTP-01 by a plain-HTTP GET of
// /.well-known/acme-challenge/<token> with Host: <name> to the target.
//
// autocert's own test CA (acme/autocert/internal/acmetest) is internal to
// x/crypto and cannot be imported; this one is written for bwf. It is
// shared by internal/web's unit tests and test/e2e (it was a _test.go
// file in internal/web, which test/e2e cannot import).
//
// Two certificate pools matter to a user of the fake: DirectoryRoots
// trusts the directory's own HTTPS certificate (what bwfd's ACME client
// must trust, daemon.Config.ACMERoots), and IssuerRoots trusts the
// certificates the fake issues (what a browser of the web UI must trust).
type ACMECA struct {
	srv *httptest.Server

	caKey  *ecdsa.PrivateKey
	caCert *x509.Certificate
	roots  *x509.CertPool

	release chan struct{} // closed at cleanup: ends hanging requests

	mu         sync.Mutex
	challenges []string          // offered challenge types
	mode       string            // ACMEModeOK, ACMEModeRefuse or ACMEModeHang
	lifetime   time.Duration     // issued certificates' validity from now
	target     string            // the web listener's address
	accounts   map[string]string // kid -> JWK thumbprint
	authzs     []*acmeAuthz
	orders     []*acmeOrder
	validated  []string // "<type> <name> ok|<error>", in order
	nOrders    int
	nIssued    int
}

type acmeAuthz struct {
	name   string
	status string
	thumb  string
	chals  []*acmeChal
}

type acmeChal struct {
	typ, token, status string
}

type acmeOrder struct {
	names  []string
	authz  []int
	status string
	thumb  string
	chain  []byte // PEM, once issued
}

// NewACMECA starts a fake directory offering the given challenge types
// (default both).
func NewACMECA(t testing.TB, challenges ...string) *ACMECA {
	t.Helper()
	if len(challenges) == 0 {
		challenges = []string{ChallengeTLSALPN, ChallengeHTTP}
	}
	f := &ACMECA{challenges: challenges, mode: ACMEModeOK, lifetime: 90 * 24 * time.Hour,
		accounts: map[string]string{}, release: make(chan struct{})}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{Organization: []string{"Fake ACME"}, CommonName: "Fake ACME Root"},
		NotBefore:             time.Now().Add(-48 * time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	f.caKey = key
	f.caCert, _ = x509.ParseCertificate(der)
	f.roots = x509.NewCertPool()
	f.roots.AddCert(f.caCert)
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() { close(f.release) }) // runs first (LIFO)
	return f
}

// Directory is the directory URL.
func (f *ACMECA) Directory() string { return f.srv.URL + "/dir" }

// Client is an HTTP client that trusts the directory's own (httptest)
// TLS certificate.
func (f *ACMECA) Client() *http.Client { return f.srv.Client() }

// DirectoryRoots trusts the directory's own HTTPS certificate.
func (f *ACMECA) DirectoryRoots() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(f.srv.Certificate())
	return p
}

// DirectoryCertPEM is the directory's own HTTPS certificate as PEM (for
// bwfd's BWF_TEST_ACME_ROOTS file).
func (f *ACMECA) DirectoryCertPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw})
}

// IssuerRoots trusts the certificates this fake issues.
func (f *ACMECA) IssuerRoots() *x509.CertPool { return f.roots }

// SetTarget sets the address the challenges are validated against (the
// web UI's listener).
func (f *ACMECA) SetTarget(addr string) { f.mu.Lock(); f.target = addr; f.mu.Unlock() }

// SetMode sets how new orders are answered: ACMEModeOK, ACMEModeRefuse
// or ACMEModeHang.
func (f *ACMECA) SetMode(m string) { f.mu.Lock(); f.mode = m; f.mu.Unlock() }

// SetLifetime sets the validity of the certificates issued from now.
func (f *ACMECA) SetLifetime(d time.Duration) {
	f.mu.Lock()
	f.lifetime = d
	f.mu.Unlock()
}

// Counts returns the new-order requests and the certificates issued.
func (f *ACMECA) Counts() (orders, issued int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nOrders, f.nIssued
}

// Validations returns the validation log.
func (f *ACMECA) Validations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.validated)
}

func (f *ACMECA) url(format string, a ...any) string { return f.srv.URL + fmt.Sprintf(format, a...) }

// acmeProblem answers an RFC 7807 problem.
func acmeProblem(w http.ResponseWriter, status int, typ, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"type": "urn:ietf:params:acme:error:" + typ, "detail": detail, "status": status})
}

// acmeJWS is a decoded flattened JWS (not verified).
type acmeJWS struct {
	kid, thumb string
	payload    []byte
}

func decodeJWS(r io.Reader) (acmeJWS, error) {
	var body struct{ Protected, Payload string }
	if err := json.NewDecoder(io.LimitReader(r, 1<<16)).Decode(&body); err != nil {
		return acmeJWS{}, err
	}
	ph, err := base64.RawURLEncoding.DecodeString(body.Protected)
	if err != nil {
		return acmeJWS{}, err
	}
	var hdr struct {
		KID string          `json:"kid"`
		JWK json.RawMessage `json:"jwk"`
	}
	if err := json.Unmarshal(ph, &hdr); err != nil {
		return acmeJWS{}, err
	}
	out := acmeJWS{kid: hdr.KID}
	if len(hdr.JWK) > 0 {
		var k struct{ Crv, Kty, X, Y string }
		if err := json.Unmarshal(hdr.JWK, &k); err != nil {
			return acmeJWS{}, err
		}
		// RFC 7638 thumbprint of an EC key.
		canon := fmt.Sprintf(`{"crv":%q,"kty":%q,"x":%q,"y":%q}`, k.Crv, k.Kty, k.X, k.Y)
		sum := sha256.Sum256([]byte(canon))
		out.thumb = base64.RawURLEncoding.EncodeToString(sum[:])
	}
	if out.payload, err = base64.RawURLEncoding.DecodeString(body.Payload); err != nil {
		return acmeJWS{}, err
	}
	return out, nil
}

func (f *ACMECA) handle(w http.ResponseWriter, r *http.Request) {
	nonce := make([]byte, 12)
	rand.Read(nonce)
	w.Header().Set("Replay-Nonce", base64.RawURLEncoding.EncodeToString(nonce))
	w.Header().Set("Cache-Control", "no-store")
	p := r.URL.Path
	if p == "/dir" {
		json.NewEncoder(w).Encode(map[string]any{
			"newNonce": f.url("/nonce"), "newAccount": f.url("/account"), "newOrder": f.url("/order"),
			"revokeCert": f.url("/revoke"), "keyChange": f.url("/keychange"),
			"meta": map[string]any{"termsOfService": f.url("/terms")},
		})
		return
	}
	if p == "/nonce" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		acmeProblem(w, http.StatusMethodNotAllowed, "malformed", "POST only")
		return
	}
	req, err := decodeJWS(r.Body)
	if err != nil {
		acmeProblem(w, http.StatusBadRequest, "malformed", err.Error())
		return
	}
	f.mu.Lock()
	thumb := req.thumb
	if thumb == "" {
		thumb = f.accounts[req.kid]
	}
	mode := f.mode
	f.mu.Unlock()
	parts := strings.Split(strings.Trim(p, "/"), "/")
	id := -1
	if len(parts) == 2 {
		id, _ = strconv.Atoi(parts[1])
	}
	switch parts[0] {
	case "account":
		f.mu.Lock()
		kid := ""
		for k, v := range f.accounts {
			if v == thumb {
				kid = k
			}
		}
		status := http.StatusOK
		if kid == "" {
			kid = f.url("/acct/%d", len(f.accounts))
			f.accounts[kid] = thumb
			status = http.StatusCreated
		}
		f.mu.Unlock()
		w.Header().Set("Location", kid)
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"status": "valid"})
	case "order":
		if id >= 0 {
			f.mu.Lock()
			o := f.orders[id]
			f.updateOrder(o)
			body := f.orderJSON(id)
			f.mu.Unlock()
			json.NewEncoder(w).Encode(body)
			return
		}
		f.mu.Lock()
		f.nOrders++ // every new-order request, also refused or hung ones
		f.mu.Unlock()
		switch mode {
		case ACMEModeHang:
			select {
			case <-f.release:
			case <-r.Context().Done():
			}
			acmeProblem(w, http.StatusServiceUnavailable, "serverInternal", "the fake hung")
			return
		case ACMEModeRefuse:
			acmeProblem(w, http.StatusForbidden, "rejectedIdentifier", "the fake CA refuses this name")
			return
		}
		var in struct {
			Identifiers []struct{ Type, Value string }
		}
		json.Unmarshal(req.payload, &in)
		f.mu.Lock()
		o := &acmeOrder{status: "pending", thumb: thumb}
		for _, ident := range in.Identifiers {
			z := &acmeAuthz{name: ident.Value, status: "pending", thumb: thumb}
			for _, typ := range f.challenges {
				tok := make([]byte, 16)
				rand.Read(tok)
				z.chals = append(z.chals, &acmeChal{typ: typ, token: base64.RawURLEncoding.EncodeToString(tok), status: "pending"})
			}
			o.names = append(o.names, ident.Value)
			o.authz = append(o.authz, len(f.authzs))
			f.authzs = append(f.authzs, z)
		}
		f.orders = append(f.orders, o)
		oid := len(f.orders) - 1
		body := f.orderJSON(oid)
		f.mu.Unlock()
		w.Header().Set("Location", f.url("/order/%d", oid))
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(body)
	case "authz":
		f.mu.Lock()
		if id < 0 || id >= len(f.authzs) {
			f.mu.Unlock()
			acmeProblem(w, http.StatusNotFound, "malformed", "no such authorization")
			return
		}
		var in struct{ Status string }
		json.Unmarshal(req.payload, &in)
		if in.Status == "deactivated" {
			f.authzs[id].status = "deactivated"
		}
		body := f.authzJSON(id)
		f.mu.Unlock()
		json.NewEncoder(w).Encode(body)
	case "chal":
		// /chal/<authz>-<index>
		a, b, _ := strings.Cut(parts[len(parts)-1], "-")
		zi, _ := strconv.Atoi(a)
		ci, _ := strconv.Atoi(b)
		f.mu.Lock()
		if zi < 0 || zi >= len(f.authzs) || ci < 0 || ci >= len(f.authzs[zi].chals) {
			f.mu.Unlock()
			acmeProblem(w, http.StatusNotFound, "malformed", "no such challenge")
			return
		}
		z := f.authzs[zi]
		c := z.chals[ci]
		target := f.target
		f.mu.Unlock()
		if len(req.payload) > 0 && string(req.payload) != "{}" {
			acmeProblem(w, http.StatusBadRequest, "malformed", "challenge payload must be {}")
			return
		}
		keyAuth := c.token + "." + z.thumb
		var verr error
		switch c.typ {
		case ChallengeTLSALPN:
			verr = validateTLSALPN(target, z.name, keyAuth)
		case ChallengeHTTP:
			verr = validateHTTP01(target, z.name, c.token, keyAuth)
		}
		f.mu.Lock()
		res := "ok"
		if verr != nil {
			res = verr.Error()
			c.status, z.status = "invalid", "invalid"
		} else {
			c.status, z.status = "valid", "valid"
		}
		f.validated = append(f.validated, c.typ+" "+z.name+" "+res)
		body := map[string]any{"type": c.typ, "url": f.url("/chal/%d-%d", zi, ci), "token": c.token, "status": c.status}
		f.mu.Unlock()
		json.NewEncoder(w).Encode(body)
	case "finalize":
		var in struct{ CSR string }
		json.Unmarshal(req.payload, &in)
		der, _ := base64.RawURLEncoding.DecodeString(in.CSR)
		csr, err := x509.ParseCertificateRequest(der)
		f.mu.Lock()
		defer f.mu.Unlock()
		if id < 0 || id >= len(f.orders) {
			acmeProblem(w, http.StatusNotFound, "malformed", "no such order")
			return
		}
		o := f.orders[id]
		f.updateOrder(o)
		if o.status != "ready" {
			acmeProblem(w, http.StatusForbidden, "orderNotReady", "order is "+o.status)
			return
		}
		if err != nil || csr.CheckSignature() != nil || !slices.Equal(csr.DNSNames, o.names) {
			acmeProblem(w, http.StatusBadRequest, "badCSR", "the CSR does not match the order")
			return
		}
		leaf := &x509.Certificate{
			SerialNumber:          big.NewInt(int64(100 + id)),
			Subject:               pkix.Name{CommonName: o.names[0]},
			Issuer:                f.caCert.Subject,
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().Add(f.lifetime),
			KeyUsage:              x509.KeyUsageDigitalSignature,
			ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			DNSNames:              o.names,
			BasicConstraintsValid: true,
		}
		certDER, err := x509.CreateCertificate(rand.Reader, leaf, f.caCert, csr.PublicKey, f.caKey)
		if err != nil {
			acmeProblem(w, http.StatusInternalServerError, "serverInternal", err.Error())
			return
		}
		o.chain = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}),
			pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.caCert.Raw})...)
		o.status = "valid"
		f.nIssued++
		w.Header().Set("Location", f.url("/order/%d", id))
		json.NewEncoder(w).Encode(f.orderJSON(id))
	case "cert":
		f.mu.Lock()
		defer f.mu.Unlock()
		if id < 0 || id >= len(f.orders) || f.orders[id].chain == nil {
			acmeProblem(w, http.StatusNotFound, "malformed", "no such certificate")
			return
		}
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		w.Write(f.orders[id].chain)
	default:
		acmeProblem(w, http.StatusNotFound, "malformed", "unknown resource")
	}
}

// updateOrder moves a pending order to ready or invalid by its
// authorizations. The caller holds f.mu.
func (f *ACMECA) updateOrder(o *acmeOrder) {
	if o.status != "pending" {
		return
	}
	valid := 0
	for _, i := range o.authz {
		switch f.authzs[i].status {
		case "valid":
			valid++
		case "invalid", "deactivated":
			o.status = "invalid"
			return
		}
	}
	if valid == len(o.authz) {
		o.status = "ready"
	}
}

func (f *ACMECA) orderJSON(id int) map[string]any {
	o := f.orders[id]
	ids := []map[string]string{}
	for _, n := range o.names {
		ids = append(ids, map[string]string{"type": "dns", "value": n})
	}
	urls := []string{}
	for _, i := range o.authz {
		urls = append(urls, f.url("/authz/%d", i))
	}
	m := map[string]any{"status": o.status, "identifiers": ids, "authorizations": urls, "finalize": f.url("/finalize/%d", id)}
	if o.chain != nil {
		m["certificate"] = f.url("/cert/%d", id)
	}
	return m
}

func (f *ACMECA) authzJSON(id int) map[string]any {
	z := f.authzs[id]
	chals := []map[string]any{}
	for i, c := range z.chals {
		chals = append(chals, map[string]any{"type": c.typ, "url": f.url("/chal/%d-%d", id, i), "token": c.token, "status": c.status})
	}
	return map[string]any{"status": z.status, "identifier": map[string]string{"type": "dns", "value": z.name}, "challenges": chals}
}

// idPeAcmeIdentifier is the TLS-ALPN-01 certificate extension (RFC 8737).
var idPeAcmeIdentifier = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 1, 31}

// validateTLSALPN validates TLS-ALPN-01 as a CA does.
func validateTLSALPN(target, name, keyAuth string) error {
	if target == "" {
		return errors.New("no target")
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", target, &tls.Config{
		ServerName: name, NextProtos: []string{"acme-tls/1"}, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		return fmt.Errorf("tls-alpn-01 handshake: %w", err)
	}
	defer conn.Close()
	cs := conn.ConnectionState()
	if cs.NegotiatedProtocol != "acme-tls/1" {
		return fmt.Errorf("negotiated %q, not acme-tls/1", cs.NegotiatedProtocol)
	}
	if len(cs.PeerCertificates) != 1 {
		return fmt.Errorf("%d certificates, want 1", len(cs.PeerCertificates))
	}
	crt := cs.PeerCertificates[0]
	if len(crt.DNSNames) != 1 || crt.DNSNames[0] != name {
		return fmt.Errorf("token certificate names %v", crt.DNSNames)
	}
	want := sha256.Sum256([]byte(keyAuth))
	for _, x := range crt.Extensions {
		if !x.Id.Equal(idPeAcmeIdentifier) {
			continue
		}
		var got []byte
		if _, err := asn1.Unmarshal(x.Value, &got); err != nil {
			return err
		}
		if !x.Critical || string(got) != string(want[:]) {
			return errors.New("acmeIdentifier does not match the key authorization")
		}
		return nil
	}
	return errors.New("no acmeIdentifier extension")
}

// validateHTTP01 validates HTTP-01 as a CA does: plain HTTP to the target
// with Host: name.
func validateHTTP01(target, name, token, keyAuth string) error {
	if target == "" {
		return errors.New("no target")
	}
	c, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /.well-known/acme-challenge/%s HTTP/1.1\r\nHost: %s\r\nUser-Agent: fake-acme\r\nConnection: close\r\n\r\n", token, name)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http-01: status %d", resp.StatusCode)
	}
	if strings.TrimSpace(string(b)) != keyAuth {
		return errors.New("http-01: wrong key authorization")
	}
	return nil
}
