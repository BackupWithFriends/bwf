package web

import (
	"errors"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// The request pipeline of contracts §20.4, outermost first: security
// headers, the Host allow-list, the cross-origin check, routing (with the
// mux's own 404 and 405 replaced by our pages), then per route the body
// limits, the session and CSRF token, the first-run gate and the route's
// auth requirement (route in pages.go).

// csp is the Content-Security-Policy of every answer: no inline script or
// style, no external resource, no framing.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// maxBody bounds POST bodies.
const maxBody = 64 << 10

// setSecurityHeaders sets the headers every answer carries (pages,
// redirects, errors, static files). There is never an HSTS header: with a
// self-signed certificate it would turn the browser's overridable warning
// into an error the user cannot get past.
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), usb=()")
}

// buildHandler assembles the chain.
func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)

	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.renderError(w, r, nil, http.StatusForbidden, "This request came from another site and was refused.")
	}))
	routed := s.dispatch(mux)
	guarded := cop.Handler(s.refererCheck(routed))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w.Header())
		host, ok := s.hostAllowed(r.Host, s.reqPlain(r))
		if !ok {
			// Before sessions: a refused request never creates or reads
			// one.
			s.renderHostRefused(w, host)
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// refererCheck adds two checks to http.CrossOriginProtection for a
// state-changing request: an Origin header, when present, must be this
// origin even if Sec-Fetch-Site says same-origin (the standard library
// then ignores Origin; no browser sends both disagreeing, so a
// disagreement is refused); and a request with neither header but a
// Referer from another origin is refused.
func (s *Server) refererCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead
		if origins := r.Header.Values("Origin"); unsafe && len(origins) > 0 {
			for _, o := range origins {
				if !strings.EqualFold(o, s.reqScheme(r)+"://"+r.Host) {
					s.renderError(w, r, nil, http.StatusForbidden, "This request came from another site and was refused.")
					return
				}
			}
		}
		if unsafe && r.Header.Get("Sec-Fetch-Site") == "" && r.Header.Get("Origin") == "" {
			if ref := r.Header.Get("Referer"); ref != "" {
				u, err := url.Parse(ref)
				if err != nil || u.Scheme != s.reqScheme(r) || !strings.EqualFold(u.Host, r.Host) {
					s.renderError(w, r, nil, http.StatusForbidden, "This request came from another site and was refused.")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// dispatch routes through mux, but answers a path that matches nothing,
// or a known path with a wrong method, with our own pages instead of the
// standard library's plain text.
func (s *Server) dispatch(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, pattern := mux.Handler(r)
		if pattern != "" {
			// ServeHTTP again, so that the mux sets the path values.
			mux.ServeHTTP(w, r)
			return
		}
		// Ask the mux's own handler what it would answer (404, 405 with
		// Allow, or a redirect to a cleaned path) without its body.
		probe := &statusProbe{header: http.Header{}}
		h.ServeHTTP(probe, r)
		switch probe.status {
		case http.StatusMethodNotAllowed:
			if allow := probe.header.Get("Allow"); allow != "" {
				w.Header().Set("Allow", allow)
			}
			s.renderError(w, r, s.sessionOf(r), http.StatusMethodNotAllowed, "This address does not accept that kind of request.")
		case http.StatusMovedPermanently, http.StatusPermanentRedirect:
			if loc := probe.header.Get("Location"); strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
				s.redirect(w, r, loc)
				return
			}
			s.notFound(w, r)
		default:
			s.notFound(w, r)
		}
	})
}

// notFound: signed in, the 404 page; otherwise a 303 to /login, or to
// /setup during first run.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionOf(r)
	switch {
	case s.firstRun():
		s.redirect(w, r, "/setup")
	case sess == nil || !sess.authenticated:
		s.redirect(w, r, "/login")
	default:
		s.renderError(w, r, sess, http.StatusNotFound, "There is no page at this address.")
	}
}

// statusProbe records a handler's status and headers and drops its body.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header { return p.header }
func (p *statusProbe) Write(b []byte) (int, error) {
	if p.status == 0 {
		p.status = http.StatusOK
	}
	return len(b), nil
}
func (p *statusProbe) WriteHeader(code int) {
	if p.status == 0 {
		p.status = code
	}
}

// checkBody enforces the POST rules: form encoding, at most 64 KiB. It
// parses the form; on failure it has answered.
func (s *Server) checkBody(w http.ResponseWriter, r *http.Request, sess *session) bool {
	ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || ct != "application/x-www-form-urlencoded" {
		s.renderError(w, r, sess, http.StatusUnsupportedMediaType, "This form was sent in a format the server does not accept.")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.renderError(w, r, sess, http.StatusRequestEntityTooLarge, "This form is too large.")
		} else {
			s.renderError(w, r, sess, http.StatusBadRequest, "This form could not be read.")
		}
		return false
	}
	return true
}

// hostAllowed checks a request's Host against the allow-list (contracts
// §20.4): any IP literal, localhost, the host name and its first label,
// each also with .local, and settings.web.allowed_hosts. Over plain HTTP
// (a device on loopback, §25.1.2) only localhost and loopback IP literals:
// the pages are for this computer only, and a DNS-rebinding page sends its
// own name. The port is never compared. plain is the request's mode
// (reqPlain): a box's loopback plain-HTTP request has the plain rules too.
// It returns the normalised host (for the refusal page).
func (s *Server) hostAllowed(hostport string, plain bool) (string, bool) {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return host, false
	}
	// A DNS-rebinding page can only send a name, never an IP literal.
	if ip, err := netip.ParseAddr(host); err == nil {
		return host, !plain || (ip.Zone() == "" && ip.Unmap().IsLoopback())
	}
	if plain {
		return host, host == "localhost"
	}
	for _, a := range s.allowList() {
		if host == a {
			return host, true
		}
	}
	return host, false
}

// allowList is the effective list of DNS names (Info, hostAllowed). Over
// plain HTTP it is localhost alone (contracts §25.1.2).
func (s *Server) allowList() []string {
	out := []string{"localhost"}
	if s.plain {
		return out
	}
	add := func(n string) {
		if n == "" {
			return
		}
		for _, have := range out {
			if have == n {
				return
			}
		}
		out = append(out, n)
	}
	if s.hostname != "" {
		add(s.hostname)
		add(s.hostname + ".local")
		first, _, _ := strings.Cut(s.hostname, ".")
		add(first)
		add(first + ".local")
	}
	if s.cfg.AllowedHosts != nil {
		for _, h := range s.cfg.AllowedHosts() {
			add(strings.TrimSuffix(strings.ToLower(h), "."))
		}
	}
	// The Let's Encrypt name, while that is on (contracts §21.12.2).
	add(s.acme.domain())
	return out
}

// sourceKey is the rate-limit key of a client: its IPv4 address, or its
// IPv6 /64. No proxy header is trusted.
func sourceKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.Prefix(64)
	return p.String()
}
