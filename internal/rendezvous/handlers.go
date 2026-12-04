package rendezvous

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ServeHTTP implements http.Handler for the whole /v1 API (contracts §6).
//
// Routing is done by hand rather than with http.ServeMux, because the mux
// answers some requests itself (redirects, plain-text 404 and 405), and
// every error here must be the JSON of contracts §6.1.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer s.recoverPanic(w)

	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")

	if s.closing() {
		writeUnavailable(w, "the server is shutting down")
		return
	}

	addr := clientAddr(r, s.cfg.TrustedProxies)
	client := clientKey(addr) // rate limits and per-client waiter cap
	owner := quotaKey(addr)   // stored-bytes quota and per-network waiter cap
	if ok, retry := s.httpLimiter.allow(client); !ok {
		s.stats.httpRate.Add(1)
		h.Set("Retry-After", retrySeconds(retry))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests; slow down")
		return
	}

	parts := strings.Split(r.URL.Path, "/")
	// A path "/v1/x/y" splits into ["", "v1", "x", "y"].
	if len(parts) < 3 || parts[0] != "" || parts[1] != "v1" {
		writeError(w, http.StatusNotFound, "unknown_api", "this path or API version is not served")
		return
	}
	switch {
	case len(parts) == 3 && parts[2] == "info":
		if !allowMethods(w, r, http.MethodGet) {
			return
		}
		s.handleInfo(w)

	case len(parts) == 4 && parts[2] == "mailbox":
		if !allowMethods(w, r, http.MethodDelete) {
			return
		}
		id, ok := parseID(w, parts[3])
		if !ok {
			return
		}
		s.handleDeleteMailbox(w, id)

	case len(parts) == 5 && parts[2] == "mailbox":
		if !allowMethods(w, r, http.MethodGet, http.MethodPut) {
			return
		}
		id, slot, ok := parseIDSlot(w, parts[3], parts[4])
		if !ok {
			return
		}
		if r.Method == http.MethodPut {
			s.handlePutMailbox(w, r, id, slot, owner)
		} else {
			s.handleGetMailbox(w, r, client, owner, id, slot)
		}

	case len(parts) == 5 && parts[2] == "endpoints":
		if !allowMethods(w, r, http.MethodGet, http.MethodPut) {
			return
		}
		id, slot, ok := parseIDSlot(w, parts[3], parts[4])
		if !ok {
			return
		}
		if r.Method == http.MethodPut {
			s.handlePutEndpoint(w, r, slotKey{id, slot}, owner)
		} else {
			s.handleGetEndpoint(w, slotKey{id, slot})
		}

	default:
		writeError(w, http.StatusNotFound, "unknown_api", "this path or API version is not served")
	}
}

// handleInfo serves GET /v1/info.
func (s *Server) handleInfo(w http.ResponseWriter) {
	var info Info
	info.Software = "bwf-rendezvous"
	info.Version = s.cfg.Version
	info.APIVersions = append([]int{}, APIVersions...)
	info.EchoPorts = s.advertisedEchoPorts()
	info.Limits.MailboxBytes = MaxMailboxBody
	info.Limits.EndpointBytes = MaxEndpointBody
	info.Limits.MaxWaitSeconds = int(MaxWait / time.Second)
	info.Limits.MailboxTTLSeconds = int(MailboxTTL / time.Second)
	info.Limits.EndpointTTLSeconds = int(EndpointTTL / time.Second)
	writeJSON(w, http.StatusOK, info)
}

// handlePutMailbox serves PUT /v1/mailbox/{id}/{slot}.
func (s *Server) handlePutMailbox(w http.ResponseWriter, r *http.Request, id [32]byte, slot Slot, owner netip.Addr) {
	body, ok := readBody(w, r, MaxMailboxBody)
	if !ok {
		return
	}
	now := s.cfg.Now()
	s.mu.Lock()
	res := s.putMailboxLocked(id, slot, body, owner, now)
	s.mu.Unlock()

	switch res {
	case putCreated:
		w.WriteHeader(http.StatusCreated)
	case putIdentical:
		w.WriteHeader(http.StatusOK)
	case putConflict:
		writeError(w, http.StatusConflict, "conflict", "this mailbox slot was already written with different content")
	case putGone:
		writeError(w, http.StatusGone, "gone", "this mailbox was deleted; the invite has already been used")
	case putNoMemory:
		s.stats.httpMemory.Add(1)
		writeUnavailable(w, "the server is full; try again later")
	case putQuota:
		s.writeQuota(w)
	}
}

// quotaRetry is the Retry-After for a write refused by the per-client
// quota. Stored entries expire or are replaced over hours, not seconds.
const quotaRetry = "600"

// writeQuota answers 429 for a write refused by the per-client quota.
func (s *Server) writeQuota(w http.ResponseWriter) {
	s.stats.httpQuota.Add(1)
	w.Header().Set("Retry-After", quotaRetry)
	writeError(w, http.StatusTooManyRequests, "rate_limited", "too much is stored from this network; try again later")
}

// handleDeleteMailbox serves DELETE /v1/mailbox/{id}. It always answers
// 204, so it is idempotent.
func (s *Server) handleDeleteMailbox(w http.ResponseWriter, id [32]byte) {
	now := s.cfg.Now()
	s.mu.Lock()
	s.deleteMailboxLocked(id, now)
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// handleGetMailbox serves GET /v1/mailbox/{id}/{slot}?wait=N, the long poll
// of contracts §6.2. A long poll is held only on a mailbox that exists: the
// inviter writes slot a before it waits for slot b, so nobody needs to
// wait on a mailbox that is not there, and refusing that keeps idle
// clients from occupying the waiter caps for free.
func (s *Server) handleGetMailbox(w http.ResponseWriter, r *http.Request, client, owner netip.Addr, id [32]byte, slot Slot) {
	wait, err := parseWait(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	key := slotKey{id, slot}

	s.mu.Lock()
	body, gone, exists := s.lookupSlotLocked(key)
	if body != nil || gone || !exists || wait == 0 {
		s.mu.Unlock()
		writeSlot(w, body, gone)
		return
	}
	// Park. Check the caps and register under the same lock as the lookup
	// above, so a PUT cannot slip in between and be missed.
	if s.waitersByIP[client] >= s.cfg.MaxWaitersPerIP || s.waitersByNet[owner] >= s.cfg.MaxWaitersPerNet ||
		s.waiterCount >= s.cfg.MaxWaitersTotal {
		s.mu.Unlock()
		s.stats.httpWait.Add(1)
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many waiting requests; try again shortly")
		return
	}
	if !s.fitsLocked(costPerWaiter) {
		s.mu.Unlock()
		s.stats.httpMemory.Add(1)
		writeUnavailable(w, "the server is full; try again later")
		return
	}
	ws := s.waiters[key]
	if ws == nil {
		ws = &waitSet{ch: make(chan struct{})}
		s.waiters[key] = ws
	}
	ws.n++
	s.waitersByIP[client]++
	s.waitersByNet[owner]++
	s.waiterCount++
	s.memory += costPerWaiter
	s.mu.Unlock()

	// The wait uses the real clock even when cfg.Now is fake: it is about
	// holding a connection, not about expiry.
	timer := time.NewTimer(wait)
	var woken, closed bool
	select {
	case <-ws.ch:
		woken = true
	case <-timer.C:
	case <-s.done:
		closed = true
	case <-r.Context().Done():
		// The client went away. Release the waiter; the reply goes nowhere.
	}
	timer.Stop()

	s.mu.Lock()
	ws.n--
	if ws.n == 0 && s.waiters[key] == ws {
		delete(s.waiters, key)
	}
	if s.waitersByIP[client]--; s.waitersByIP[client] <= 0 {
		delete(s.waitersByIP, client)
	}
	if s.waitersByNet[owner]--; s.waitersByNet[owner] <= 0 {
		delete(s.waitersByNet, owner)
	}
	s.waiterCount--
	s.memory -= costPerWaiter
	if closed && !woken {
		s.mu.Unlock()
		writeUnavailable(w, "the server is shutting down")
		return
	}
	body, gone, _ = s.lookupSlotLocked(key)
	s.mu.Unlock()
	writeSlot(w, body, gone)
}

// lookupSlotLocked returns the body of a mailbox slot (nil if empty),
// whether the mailbox is tombstoned, and whether it exists at all.
func (s *Server) lookupSlotLocked(k slotKey) (body []byte, gone, exists bool) {
	mb := s.mailboxLocked(k.id, s.cfg.Now())
	if mb == nil {
		return nil, false, false
	}
	if mb.tombstone {
		return nil, true, true
	}
	return mb.slots[k.slot.index()], false, true
}

// writeSlot answers a mailbox GET: 410 if deleted, 200 with the body if
// present, 404 otherwise.
func writeSlot(w http.ResponseWriter, body []byte, gone bool) {
	switch {
	case gone:
		writeError(w, http.StatusGone, "gone", "this mailbox was deleted; the invite has already been used")
	case body != nil:
		writeBlob(w, body)
	default:
		writeError(w, http.StatusNotFound, "not_found", "nothing has been written here yet")
	}
}

// handlePutEndpoint serves PUT /v1/endpoints/{id}/{slot}.
func (s *Server) handlePutEndpoint(w http.ResponseWriter, r *http.Request, k slotKey, owner netip.Addr) {
	body, ok := readBody(w, r, MaxEndpointBody)
	if !ok {
		return
	}
	now := s.cfg.Now()
	s.mu.Lock()
	res := s.putEndpointLocked(k, body, owner, now)
	s.mu.Unlock()
	switch res {
	case putNoMemory:
		s.stats.httpMemory.Add(1)
		writeUnavailable(w, "the server is full; try again later")
	case putQuota:
		s.writeQuota(w)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleGetEndpoint serves GET /v1/endpoints/{id}/{slot}. There is no long
// poll; wait is ignored.
func (s *Server) handleGetEndpoint(w http.ResponseWriter, k slotKey) {
	now := s.cfg.Now()
	s.mu.Lock()
	var body []byte
	if ep := s.endpointLocked(k, now); ep != nil {
		body = ep.body
	}
	s.mu.Unlock()
	if body == nil {
		writeError(w, http.StatusNotFound, "not_found", "no endpoint has been published here")
		return
	}
	writeBlob(w, body)
}

// recoverPanic turns a panic in a handler into a 500 and one log line. The
// log line names the code location only: not the request, and not the
// panic value or a full traceback, because Go tracebacks print argument
// values and an ID passed by value could appear in them.
func (s *Server) recoverPanic(w http.ResponseWriter) {
	v := recover()
	if v == nil {
		return
	}
	if v == http.ErrAbortHandler {
		panic(v) // the standard library's way to abort a response quietly
	}
	pcs := make([]uintptr, 32)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var where []string
	for {
		f, more := frames.Next()
		where = append(where, fmt.Sprintf("%s (%s:%d)", f.Function, f.File, f.Line))
		if !more {
			break
		}
	}
	s.logger.Error("panic in HTTP handler", "type", fmt.Sprintf("%T", v), "stack", strings.Join(where, "\n"))
	writeError(w, http.StatusInternalServerError, "internal", "internal server error")
}

// allowMethods checks r.Method against the allowed methods. If it is not
// allowed it answers 405 with an Allow header and returns false.
func allowMethods(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	return false
}

// parseID decodes a path ID: exactly 64 lowercase hex characters. On error
// it answers 400 (without repeating the ID) and returns false.
func parseID(w http.ResponseWriter, s string) ([32]byte, bool) {
	var id [32]byte
	if !isLowerHex64(s) {
		writeError(w, http.StatusBadRequest, "bad_request", "an ID must be 64 lowercase hex characters")
		return id, false
	}
	_, _ = hex.Decode(id[:], []byte(s))
	return id, true
}

// isLowerHex64 reports whether s is exactly 64 characters of [0-9a-f].
func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// parseIDSlot decodes an ID and a slot ("a" or "b") from the path.
func parseIDSlot(w http.ResponseWriter, idStr, slotStr string) ([32]byte, Slot, bool) {
	id, ok := parseID(w, idStr)
	if !ok {
		return id, 0, false
	}
	if slotStr != "a" && slotStr != "b" {
		writeError(w, http.StatusBadRequest, "bad_request", "the slot must be a or b")
		return id, 0, false
	}
	return id, Slot(slotStr[0]), true
}

// parseWait parses the optional wait query parameter: a non-negative
// decimal number of seconds, clamped to MaxWait. Absent means 0.
func parseWait(q map[string][]string) (time.Duration, error) {
	vals := q["wait"]
	if len(vals) == 0 {
		return 0, nil
	}
	if len(vals) > 1 {
		return 0, errors.New("wait given more than once")
	}
	v := vals[0]
	if v == "" || len(v) > 9 || strings.TrimLeft(v, "0123456789") != "" {
		return 0, errors.New("wait must be a whole number of seconds")
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, errors.New("wait must be a whole number of seconds")
	}
	d := time.Duration(n) * time.Second
	return min(d, MaxWait), nil
}

// readBody reads a PUT body of 1..limit bytes. On error it answers 413 or
// 400 and returns false. The result is a copy of exactly its own length:
// io.ReadAll returns a slice with a larger backing array (at least 512
// bytes), and a stored body would keep all of it alive.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	if r.ContentLength > limit {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the body is larger than %d bytes", limit))
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the body is larger than %d bytes", limit))
		return nil, false
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return nil, false
	case len(body) == 0:
		writeError(w, http.StatusBadRequest, "bad_request", "the body is empty")
		return nil, false
	}
	exact := make([]byte, len(body))
	copy(exact, body)
	return exact, true
}

// retrySeconds formats d as a Retry-After value: whole seconds, rounded
// up, at least 1.
func retrySeconds(d time.Duration) string {
	sec := int64((d + time.Second - 1) / time.Second)
	return strconv.FormatInt(max(sec, 1), 10)
}

// writeUnavailable answers 503 with Retry-After: 60.
func writeUnavailable(w http.ResponseWriter, msg string) {
	w.Header().Set("Retry-After", "60")
	writeError(w, http.StatusServiceUnavailable, "unavailable", msg)
}

// errorBody is the JSON body of every error response.
type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// writeError answers with a JSON error. msg must never contain an ID.
// A 429 or 503 also closes the connection, so that a refused client does
// not keep an idle connection (and its memory) open.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		w.Header().Set("Connection", "close")
	}
	writeJSON(w, status, errorBody{Error: code, Message: msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		// Cannot happen with our fixed types.
		status, b = http.StatusInternalServerError, []byte(`{"error":"internal","message":"internal server error"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)+1))
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

// writeBlob answers 200 with an opaque stored body.
func writeBlob(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
