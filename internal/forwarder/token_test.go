package forwarder

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

const testToken = "abcDEF0123456789abcDEF0123456789abcDEF01234"

func tokenRequest(t *testing.T, f *Forwarder, auth string, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", "http://"+f.Addr().String()+path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func basic(user, pass string) string {
	r, _ := http.NewRequest("GET", "http://x/", nil)
	r.SetBasicAuth(user, pass)
	return r.Header.Get("Authorization")
}

func TestTokenCheck(t *testing.T) {
	be := backend(t)
	f := listen(t, Config{Dial: dialTo(be.Listener.Addr().String()), Token: testToken})
	if code, body := tokenRequest(t, f, basic("bwf", testToken), "/config"); code != 200 || body != "got GET " {
		t.Fatalf("right token: %d %q", code, body)
	}
	for name, auth := range map[string]string{
		"missing":    "",
		"wrong":      basic("bwf", testToken+"x"),
		"wrong user": basic("restic", testToken),
		"bearer":     "Bearer " + testToken,
	} {
		code, body := tokenRequest(t, f, auth, "/config")
		if code != 401 || strings.Contains(body, testToken) {
			t.Errorf("%s: %d %q", name, code, body)
		}
	}
	// A partner forwarder without a token is unchanged: no check at all.
	plain := listen(t, Config{Dial: dialTo(be.Listener.Addr().String())})
	if code, _ := tokenRequest(t, plain, "", "/x"); code != 200 {
		t.Fatalf("no-token forwarder: %d", code)
	}
}

// TestTokenSecondRequestPasses: one check per connection; a second request
// on the same keep-alive connection is forwarded without one.
func TestTokenSecondRequestPasses(t *testing.T) {
	be := backend(t)
	f := listen(t, Config{Dial: dialTo(be.Listener.Addr().String()), Token: testToken})
	c, err := net.Dial("tcp", f.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	send := func(auth string, path string) int {
		req, _ := http.NewRequest("PUT", "http://x"+path, strings.NewReader("body"))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if err := req.Write(c); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(r, req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if send(basic("bwf", testToken), "/a") != 200 {
		t.Fatal("first request")
	}
	if send("", "/b") != 200 {
		t.Fatal("second request on the same connection was refused")
	}
}

func TestTokenHeadLimits(t *testing.T) {
	be := backend(t)
	f := listen(t, Config{Dial: dialTo(be.Listener.Addr().String()), Token: testToken})
	// A head larger than 8 KiB is refused.
	c, _ := net.Dial("tcp", f.Addr().String())
	defer c.Close()
	big := "GET / HTTP/1.1\r\nHost: x\r\nX-Pad: " + strings.Repeat("a", 9000) + "\r\nAuthorization: " + basic("bwf", testToken) + "\r\n\r\n"
	go c.Write([]byte(big))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil || resp.StatusCode != 401 {
		t.Fatalf("large head: %v %v", resp, err)
	}
	// A client that stalls without finishing its head is cut after 5 s.
	c2, _ := net.Dial("tcp", f.Addr().String())
	defer c2.Close()
	c2.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n"))
	start := time.Now()
	c2.SetReadDeadline(time.Now().Add(15 * time.Second))
	b, _ := io.ReadAll(c2)
	if el := time.Since(start); el < 4*time.Second || el > 12*time.Second || !bytes.Contains(b, []byte(" 401 ")) {
		t.Fatalf("stall: after %v got %q", el, b)
	}
}

// TestTokenDownReason: with a token, the down answer carries the device's
// reason.
func TestTokenDownReason(t *testing.T) {
	f := listen(t, Config{Dial: dialTo("127.0.0.1:1"), Token: testToken, Ready: func() bool { return false },
		DownReason: "bwf tunnel to the server is down"})
	req, _ := http.NewRequest("GET", "http://"+f.Addr().String()+"/", nil)
	req.Header.Set("Authorization", basic("bwf", testToken))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 503 || resp.Status != "503 bwf tunnel to the server is down" {
		t.Fatalf("status %q", resp.Status)
	}
}
