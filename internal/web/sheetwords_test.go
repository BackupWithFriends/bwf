package web

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/household"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The daemon's sheet errors in the printed sheet's terms. The messages
// come from the real household.SheetError, so a change of its wording
// fails here instead of silently showing CLI positions.
func TestExplainSheetError(t *testing.T) {
	for _, c := range []struct {
		err  household.SheetError
		want []string
		not  []string
	}{
		{household.SheetError{Unknown: []int{11}}, []string{"row 3, word 1 (key word 9)"}, []string{"positions", "11"}},
		{household.SheetError{Unknown: []int{36, 5}}, []string{"row 8, word 1 (key word 29)", "the check word of row 1", "these words"}, []string{"36"}},
		{household.SheetError{Unknown: []int{41, 42}}, []string{"the first check word at the end", "the second check word at the end"}, nil},
		{household.SheetError{BadRows: []int{1}}, []string{"in row 1 (its check word"}, []string{"rows 1"}},
		{household.SheetError{BadRows: []int{2, 7}}, []string{"in rows 2, 7"}, nil},
		{household.SheetError{FinalMismatch: true}, []string{"the two check words at the end of the sheet do not match"}, []string{"41", "42"}},
	} {
		got := explainSheetError(c.err.Error())
		for _, w := range c.want {
			if !strings.Contains(strings.ToLower(got), strings.ToLower(w)) {
				t.Errorf("%+v: %q lacks %q", c.err, got, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%+v: %q still has %q", c.err, got, w)
			}
		}
		if strings.HasPrefix(got, "recovery sheet:") || got[:1] != strings.ToUpper(got[:1]) {
			t.Errorf("%q: prefix or case", got)
		}
	}
	if got := explainSheetError("something else"); got != "Something else" {
		t.Errorf("unknown text: %q", got)
	}
}

// The printed sheet can be typed or pasted with its numbers and
// headings; the 42 words reach the daemon in order.
func TestImportTypedLikeThePrintedSheet(t *testing.T) {
	f := newFakeAPI(t, true)
	e := newEnv(t, envOpts{fakeData: f})
	b := e.browser()
	e.login(b)
	var text strings.Builder
	text.WriteString("Row Key words Check\n")
	for r := 0; r < 8; r++ {
		text.WriteString(string(rune('1' + r)))
		for i := 0; i < 4; i++ {
			text.WriteString(" " + strconv.Itoa(r*4+i+1) + " " + sheetWordList[r*5+i])
		}
		text.WriteString(" " + sheetWordList[r*5+4] + "\n")
	}
	text.WriteString("Check " + sheetWordList[40] + ", " + sheetWordList[41] + ".\n")
	// A sheet error from the daemon, in the sheet's terms.
	f.mu.Lock()
	f.errs["POST /v1/recovery/import"] = localapi.ErrorBody{Error: "bad_request", Message: (&household.SheetError{Unknown: []int{11}}).Error()}
	f.mu.Unlock()
	p := b.Submit(b.Get("/recovery/import"), "import-form", url.Values{"words": {strings.Join(sheetWordList, " ")}})
	if !strings.Contains(p.Body, "row 3, word 1 (key word 9)") || strings.Contains(p.Body, "positions 11") {
		t.Errorf("sheet error not translated: %d", p.Status)
	}
	f.mu.Lock()
	delete(f.errs, "POST /v1/recovery/import")
	f.mu.Unlock()
	// A wrong count says how many words there are, in words.
	p = b.Submit(b.Get("/recovery/import"), "import-form", url.Values{"words": {"1 alpha 2 beta"}})
	if p.Status != 400 || !strings.Contains(p.Body, "This has 2 words") {
		t.Errorf("short sheet: %d", p.Status)
	}
	e.api.Calls()
	p = b.Submit(b.Get("/recovery/import"), "import-form", url.Values{"words": {text.String()}})
	if !strings.HasSuffix(p.URL, "/recovery") {
		t.Fatalf("import of the pasted sheet: %d %s", p.Status, p.Body)
	}
	var req localapi.RecoveryImportRequest
	for _, c := range e.api.Calls() {
		if c.Path == "/v1/recovery/import" {
			if err := json.Unmarshal([]byte(c.Body), &req); err != nil {
				t.Fatal(err)
			}
		}
	}
	if strings.Join(req.Words, " ") != strings.Join(sheetWordList, " ") {
		t.Errorf("words sent: %v", req.Words)
	}
	// The final-check notice (no miscopied positions) is shown too; it
	// was dropped.
	f2 := newFakeAPI(t, true)
	f2.importResult = &localapi.RecoveryStatus{Initialized: true, Notice: "word 41 or 42 was copied wrong. Print a new sheet with bwf recovery show."}
	e2 := newEnv(t, envOpts{fakeData: f2})
	b2 := e2.browser()
	e2.login(b2)
	p = b2.Submit(b2.Get("/recovery/import"), "import-form", url.Values{"words": {strings.Join(sheetWordList, " ")}})
	if msg, _ := p.ByID("flash"); !strings.Contains(msg, "check words at the end") || strings.Contains(msg, "bwf") ||
		!strings.Contains(msg, "Do not pair again") {
		t.Errorf("final-check notice or the after-import note %q", msg)
	}
	if p := b2.Get("/recovery"); !strings.Contains(p.Body, "on this server since") {
		t.Error("the recovery page says the key was made at the import time")
	}
	if p := b2.Get("/recovery/remote-sets"); !strings.Contains(p.Body, "Replace their server") {
		t.Error("remote sets with no friends gives no hint")
	}
}
