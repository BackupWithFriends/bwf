package web

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestTimeFuncsZero calls every template function that takes a time.Time
// with a zero time: none may return text with a year-zero date (contracts
// §28.1.1).
func TestTimeFuncsZero(t *testing.T) {
	s := &Server{}
	zt := reflect.ValueOf(time.Time{})
	n := 0
	for name, fn := range s.funcs() {
		v := reflect.ValueOf(fn)
		ft := v.Type()
		if ft.NumIn() != 1 || ft.In(0) != zt.Type() {
			continue
		}
		n++
		out := v.Call([]reflect.Value{zt})
		got, ok := out[0].Interface().(string)
		if !ok {
			continue
		}
		if strings.Contains(got, "0001") || strings.Contains(got, "0000") || strings.Contains(got, "LMT") {
			t.Errorf("%s(zero) = %q", name, got)
		}
		switch name {
		case "ago", "when":
			if got != "never" {
				t.Errorf("%s(zero) = %q, want never", name, got)
			}
		case "until":
			if got != "not planned" {
				t.Errorf("until(zero) = %q", got)
			}
		case "rfc3339":
			if got != "" {
				t.Errorf("rfc3339(zero) = %q", got)
			}
		}
	}
	if n < 4 {
		t.Errorf("only %d time functions found", n)
	}
}
