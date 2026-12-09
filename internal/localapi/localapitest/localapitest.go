// Package localapitest serves a fake local API on a unix socket, for the
// tests of programs that talk to bwfd with localapi.Client (contracts
// §26.14.2). Answers are set per "METHOD /path"; every request is
// recorded; Down and Up stop and restart the fake as a daemon that stops
// and starts again would.
//
// Only tests import this package (and test/e2e); bwfd and bwf do not
// link it.
package localapitest

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Call is one request the fake received.
type Call struct {
	Method, Path, Body string
}

// Handler answers one route. body is the request body, already read.
type Handler func(w http.ResponseWriter, r *http.Request, body []byte)

// Server is the fake local API.
type Server struct {
	t testing.TB
	// Socket is the unix socket path the fake listens on.
	Socket string

	mu       sync.Mutex
	routes   map[string]Handler
	calls    []Call
	srv      *http.Server
	inFlight int
	maxIn    int
}

// New starts a fake on a unix socket in a short temporary directory
// (socket paths are limited to about 100 bytes). It is stopped at the
// end of the test. A route that has no answer set answers 404
// unknown_api, as bwfd does.
func New(t testing.TB) *Server {
	t.Helper()
	dir, err := os.MkdirTemp("", "lat")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{t: t, Socket: filepath.Join(dir, "s.sock"), routes: map[string]Handler{}}
	t.Cleanup(func() {
		s.Down()
		os.RemoveAll(dir)
	})
	s.Up()
	return s
}

// Client returns a local API client for the fake.
func (s *Server) Client() *localapi.Client { return localapi.NewClient(s.Socket) }

// Set makes "METHOD /path" answer status with body encoded as JSON (nil:
// no body). An error answer is a localapi.ErrorBody.
func (s *Server) Set(route string, status int, body any) {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			s.t.Fatalf("localapitest: encoding the answer of %s: %v", route, err)
		}
	}
	s.Handle(route, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		if raw != nil {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		w.Write(raw)
	})
}

// SetError makes route answer status with an error body (code, message).
func (s *Server) SetError(route string, status int, code, message string) {
	s.Set(route, status, localapi.ErrorBody{Error: code, Message: message})
}

// Handle makes route answer with h.
func (s *Server) Handle(route string, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[route] = h
}

// Calls returns the requests received so far, oldest first.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// ResetCalls forgets the requests received so far.
func (s *Server) ResetCalls() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}

// MaxInFlight is the largest number of requests the fake has served at
// the same time.
func (s *Server) MaxInFlight() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxIn
}

// Down stops the fake: the listener and every open connection (a
// kept-alive client connection too) are closed and the socket file is
// removed, so that the next request finds no daemon. It does nothing
// while down.
func (s *Server) Down() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	os.Remove(s.Socket)
}

// Up starts the fake again on the same socket. It does nothing while up.
func (s *Server) Up() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		return
	}
	os.Remove(s.Socket)
	ln, err := net.Listen("unix", s.Socket)
	if err != nil {
		s.t.Fatalf("localapitest: listen: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(s.serve)}
	s.srv = srv
	go srv.Serve(ln)
}

// serve records the request and answers it from the routes.
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	route := r.Method + " " + r.URL.Path
	s.mu.Lock()
	s.calls = append(s.calls, Call{Method: r.Method, Path: r.URL.Path, Body: string(body)})
	s.inFlight++
	if s.inFlight > s.maxIn {
		s.maxIn = s.inFlight
	}
	h := s.routes[route]
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
	}()
	if h == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(localapi.ErrorBody{Error: localapi.CodeUnknownAPI, Message: "unknown local API path " + route})
		return
	}
	h(w, r, body)
}
