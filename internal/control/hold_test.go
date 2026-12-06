package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestHoldEndpoints: POST /v1/hold reaches the daemon with the caller's
// pairing, validates the body, and the client decodes the report; put
// back maps ErrNotFrozen to 409; nil handlers are 404 unknown_api.
func TestHoldEndpoints(t *testing.T) {
	var gotID string
	var gotReq HoldRequest
	srv := newTestServer(t, ServerConfig{
		Hold: func(id string, req HoldRequest) (HoldReport, error) {
			gotID, gotReq = id, req
			return HoldReport{Storer: HoldSetting{Value: HoldValue{Days: 30}}, Owner: HoldSetting{Known: true, Value: *req.Setting},
				Effective: HoldValue{UntilApproved: true}, FrozenByOwner: *req.Freeze, WindowS: 86400}, nil
		},
		PutBack: func(_ context.Context, id string, repos []string) (PutBackResult, error) {
			if len(repos) == 1 && repos[0] == "default" {
				return PutBackResult{}, fmt.Errorf("x: %w", ErrNotFrozen)
			}
			return PutBackResult{PutBack: 3, Remaining: int64(len(repos))}, nil
		},
	})
	c := clientFor(t, srv, nil)
	ctx := context.Background()
	yes := true
	rep, err := c.Hold(ctx, partnerAddr, 1, HoldRequest{Setting: &HoldValue{UntilApproved: true}, Freeze: &yes})
	if err != nil || gotID != "p1" || !gotReq.Setting.UntilApproved || !*gotReq.Freeze ||
		!rep.Effective.UntilApproved || !rep.FrozenByOwner || !rep.Owner.Known || !rep.Frozen() {
		t.Fatalf("%+v %v (req %+v)", rep, err, gotReq)
	}
	// Bad bodies: 400.
	for _, body := range []string{`{}`, `{"setting":{"days":30}}`, `{"freeze":false}`,
		`{"setting":{"days":6},"freeze":false}`, `{"setting":{"days":366},"freeze":false}`,
		`{"setting":{"days":30,"until_approved":true},"freeze":false}`, `not json`} {
		resp, err := http.Post(srv.URL+"/v1/hold", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", body, resp.StatusCode)
		}
	}
	if resp, _ := http.Get(srv.URL + "/v1/hold"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /v1/hold: %d", resp.StatusCode)
	}

	res, err := c.PutBack(ctx, partnerAddr, 1, nil)
	if err != nil || res.PutBack != 3 || res.Remaining != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	_, err = c.PutBack(ctx, partnerAddr, 1, []string{"default"})
	var re *ResponseError
	if !errors.As(err, &re) || re.Status != http.StatusConflict || re.Code != "not_frozen" {
		t.Fatalf("not frozen: %v", err)
	}
	if _, err := c.PutBack(ctx, partnerAddr, 1, []string{"Bad/id"}); !errors.As(err, &re) || re.Status != 400 {
		t.Fatalf("bad id: %v", err)
	}

	// An older storer: no handlers.
	old := clientFor(t, newTestServer(t, ServerConfig{}), nil)
	no := false
	if _, err := old.Hold(ctx, partnerAddr, 1, HoldRequest{Setting: &HoldValue{Days: 30}, Freeze: &no}); !errors.As(err, &re) || re.Status != 404 || re.Code != "unknown_api" {
		t.Fatalf("older storer hold: %v", err)
	}
	if _, err := old.PutBack(ctx, partnerAddr, 1, nil); !errors.As(err, &re) || re.Status != 404 {
		t.Fatalf("older storer put back: %v", err)
	}
}

// TestHoldStatusValidation: the client refuses a report with too many or
// malformed corrupt object names, or an invalid hold setting.
func TestHoldStatusValidation(t *testing.T) {
	name := "data/" + strings.Repeat("ab", 32)
	good := StatusResponse{Repositories: []RepoStatus{{ID: "default", Scrub: &ScrubStatus{CorruptFiles: 1, CorruptObjects: []string{name}}}},
		Hold: &HoldReport{Storer: HoldSetting{Value: HoldValue{Days: 30}}, Owner: HoldSetting{Value: HoldValue{Days: 30}}, Effective: HoldValue{Days: 30}}}
	many := make([]string, MaxCorruptObjects+1)
	for i := range many {
		many[i] = name
	}
	cases := map[string]func(*StatusResponse){
		"good":     func(*StatusResponse) {},
		"too many": func(s *StatusResponse) { s.Repositories[0].Scrub.CorruptObjects = many },
		"fan-out": func(s *StatusResponse) {
			s.Repositories[0].Scrub.CorruptObjects = []string{"data/ab/" + strings.Repeat("ab", 32)}
		},
		"locks": func(s *StatusResponse) {
			s.Repositories[0].Scrub.CorruptObjects = []string{"locks/" + strings.Repeat("ab", 32)}
		},
		"upper": func(s *StatusResponse) {
			s.Repositories[0].Scrub.CorruptObjects = []string{"data/" + strings.Repeat("AB", 32)}
		},
		"bad effective": func(s *StatusResponse) { s.Hold.Effective = HoldValue{Days: 3} },
		"bad pending":   func(s *StatusResponse) { s.Hold.Owner.Pending = &HoldPending{Value: HoldValue{}} },
		"negative held": func(s *StatusResponse) { s.Hold.HeldFiles = -1 },
	}
	for name, mod := range cases {
		sr := good
		sr.Repositories = []RepoStatus{good.Repositories[0]}
		sc := *good.Repositories[0].Scrub
		sr.Repositories[0].Scrub = &sc
		h := *good.Hold
		sr.Hold = &h
		mod(&sr)
		srv := newTestServer(t, ServerConfig{Status: func(string, int) (StatusResponse, error) { return sr, nil }})
		got, err := clientFor(t, srv, nil).Status(context.Background(), partnerAddr, 1)
		if name == "good" {
			if err != nil || got.Hold == nil || len(got.Repositories[0].Scrub.CorruptObjects) != 1 {
				t.Fatalf("good: %+v %v", got, err)
			}
			b, _ := json.Marshal(got.Hold)
			if !strings.Contains(string(b), `"frozen_by_owner_at":null`) {
				t.Errorf("hold json %s", b)
			}
			continue
		}
		if err == nil || !Answered(err) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
}
