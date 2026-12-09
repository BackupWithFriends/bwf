package alert

import (
	"strings"
	"testing"
	"time"
)

var (
	t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	kU = Key{Condition: Unreachable}
	kQ = Key{Condition: QuotaMyData, Repository: "default"}
)

// TestDiffStartsAndClearsOnce: a condition starts once, stays without new
// edges while it holds, and clears once; unknown readings change nothing.
func TestDiffStartsAndClearsOnce(t *testing.T) {
	var active []Active
	step := func(at time.Time, obs ...Observation) []Edge {
		var edges []Edge
		active, edges = Diff(active, obs, at)
		return edges
	}
	on := func(k Key, msg string) Observation { return Observation{Key: k, Reading: On, Message: msg} }
	off := func(k Key) Observation { return Observation{Key: k, Reading: Off} }
	unknown := func(k Key) Observation { return Observation{Key: k, Reading: Unknown} }

	if e := step(t0, off(kU), off(kQ)); len(e) != 0 || len(active) != 0 {
		t.Fatalf("all off: edges %v active %v", e, active)
	}
	e := step(t0.Add(time.Minute), on(kU, "gone"), unknown(kQ))
	if len(e) != 1 || e[0].Key != kU || e[0].State != Started || e[0].Message != "gone" || !e[0].Since.Equal(t0.Add(time.Minute)) {
		t.Fatalf("start: %+v", e)
	}
	// Still on, with a new message: no edge, the first message is kept.
	if e := step(t0.Add(2*time.Minute), on(kU, "gone longer")); len(e) != 0 || active[0].Message != "gone" {
		t.Fatalf("still on: %+v %+v", e, active)
	}
	// Unknown (and not observed at all): no change.
	if e := step(t0.Add(3*time.Minute), unknown(kU)); len(e) != 0 || len(active) != 1 {
		t.Fatalf("unknown cleared it: %+v %+v", e, active)
	}
	if e := step(t0.Add(4 * time.Minute)); len(e) != 0 || len(active) != 1 {
		t.Fatalf("missing observation cleared it: %+v", e)
	}
	// Off: one clear, keeping Since; then off again: nothing.
	e = step(t0.Add(5*time.Minute), off(kU))
	if len(e) != 1 || e[0].State != Cleared || !e[0].Since.Equal(t0.Add(time.Minute)) || !e[0].Time.Equal(t0.Add(5*time.Minute)) ||
		!strings.Contains(e[0].Message, "gone") || len(active) != 0 {
		t.Fatalf("clear: %+v %+v", e, active)
	}
	if e := step(t0.Add(6*time.Minute), off(kU)); len(e) != 0 {
		t.Fatalf("second clear: %+v", e)
	}
	// Two conditions in one step, in observation order.
	e = step(t0.Add(7*time.Minute), on(kQ, "full"), on(kU, "gone"))
	if len(e) != 2 || e[0].Key != kQ || e[1].Key != kU {
		t.Fatalf("two starts: %+v", e)
	}
}

// TestDiffDoesNotModifyInput: Diff works on a copy.
func TestDiffDoesNotModifyInput(t *testing.T) {
	in := []Active{{Key: kU, Since: t0, Message: "x"}}
	Diff(in, []Observation{{Key: kU, Reading: Off}, {Key: kQ, Reading: On}}, t0)
	if len(in) != 1 || in[0].Key != kU {
		t.Fatalf("input changed: %+v", in)
	}
}

func TestNotificationText(t *testing.T) {
	n := Notification{ID: "abc", Box: "Alice's NAS", Partner: "Bob's Pi", PartnerID: "p1",
		Condition: QuotaMyData, Repository: "default", State: Started, Since: t0, Time: t0,
		Message: "Your data on Bob's Pi uses 95% of its quota."}
	n.Fill()
	if n.Schema != 1 || n.Event != EventAlert || n.Text != "bwf on Alice's NAS: "+n.Message {
		t.Fatalf("fill: %+v", n)
	}
	if s := n.Subject(); s != "[bwf] Alice's NAS: Bob's Pi quota_my_data (default) started" {
		t.Fatalf("subject %q", s)
	}
	n.Partner = "Evil\r\nBcc: x@example.org"
	if s := n.Subject(); strings.ContainsAny(s, "\r\n") {
		t.Fatalf("subject keeps a line break: %q", s)
	}
	if b := n.Body(); !strings.Contains(b, n.Message) || !strings.Contains(b, "Condition:  quota_my_data") ||
		!strings.Contains(b, "Server:     Alice's NAS\n") || !strings.Contains(b, "Friend:     ") || strings.Contains(b, "Box:") || strings.Contains(b, "Partner:") {
		t.Fatalf("body:\n%s", b)
	}
	tn := NewTest("id1", "Alice's NAS", t0)
	if tn.Event != EventTest || tn.State != EventTest || tn.Partner != "" || tn.Subject() != "[bwf] Alice's NAS: test alert" {
		t.Fatalf("test notification %+v", tn)
	}
}

// TestNoticeFill: a notification in state "notice" is an EventNotice
// (contracts §23.12); every other one stays an alert.
func TestNoticeFill(t *testing.T) {
	n := Notification{State: Notice, Condition: RemovedMyData, Box: "b", Message: "m"}
	n.Fill()
	if n.Event != EventNotice || n.Schema != 1 || n.Text != "bwf on b: m" {
		t.Fatalf("%+v", n)
	}
	a := Notification{State: Started}
	a.Fill()
	if a.Event != EventAlert {
		t.Fatalf("%+v", a)
	}
}
