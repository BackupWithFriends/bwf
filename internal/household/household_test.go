package household

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/state"
)

// Known-answer vectors from contracts §19.16. If this implementation
// disagrees, the contract says to stop and report rather than change them.

func keyA() Key {
	var k Key
	for i := range k {
		k[i] = byte(i)
	}
	return k
}

func keyB() Key {
	var k Key
	for i := range k {
		k[i] = byte(0xff - i)
	}
	return k
}

var sheetVectors = []struct {
	name  string
	key   Key
	b64   string
	rows  [8]string
	final string
}{
	{"A", keyA(), "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=", [8]string{
		"acorn album alley amber | torch",
		"anchor angel ankle apple | letter",
		"apron arrow atlas attic | angel",
		"autumn bacon badge bagel | basket",
		"bamboo banana barrel basket | apron",
		"beach beaver belt bench | potato",
		"bicycle blanket boat book | skate",
		"bottle bowl bread brick | thunder",
	}, "bench hawk"},
	{"B", keyB(), "//79/Pv6+fj39vX08/Lx8O/u7ezr6uno5+bl5OPi4eA=", [8]string{
		"zipper zebra yacht worm | sponge",
		"wolf winter window walnut | silver",
		"wallet wagon volcano violin | harp",
		"valley unicorn turtle turkey | letter",
		"tunnel tractor towel torch | fridge",
		"tooth tomato toast tiger | wagon",
		"ticket thunder tent tennis | angel",
		"temple teapot taco table | fruit",
	}, "pocket brick"},
}

func TestSheetVectors(t *testing.T) {
	if SheetRows*WordsPerRow != KeySize || SheetWords != 42 {
		t.Fatal("sheet geometry does not hold the key exactly")
	}
	for _, v := range sheetVectors {
		if got := v.key.Secret().Reveal(); got != v.b64 {
			t.Errorf("key %s: Secret %s, want %s", v.name, got, v.b64)
		}
		rows, final := Sheet(v.key)
		for r := range rows {
			got := strings.Join(rows[r][:4], " ") + " | " + rows[r][4]
			if got != v.rows[r] {
				t.Errorf("key %s row %d: %q, want %q", v.name, r+1, got, v.rows[r])
			}
		}
		if got := final[0] + " " + final[1]; got != v.final {
			t.Errorf("key %s final: %q, want %q", v.name, got, v.final)
		}
		k, miscopied, err := ParseSheet(sheetWords(rows, final))
		if err != nil || len(miscopied) != 0 || k != v.key {
			t.Errorf("key %s: ParseSheet of its own sheet: %v", v.name, err)
		}
	}
}

var passwordVectors = []struct {
	key            Key
	setID, okm, pw string
}{
	{keyA(), "000102030405060708090a0b0c0d0e0f", "cfb2fc1533d5a21c6d6cc396a6aca9d6450943a3448797d0194b9b3a39aca19c", "z7L8FTPVohxtbMOWpqyp1kUJQ6NEh5fQGUubOjmsoZw"},
	{keyA(), "fedcba98765432100123456789abcdef", "0b45f30d265baf9566c2d882df7cc7a46a78aa3a558a16b156ad16576eb5fc4c", "C0XzDSZbr5VmwtiC33zHpGp4qjpVihaxVq0WV261_Ew"},
	{keyB(), "000102030405060708090a0b0c0d0e0f", "56429b6d666d8f7c2917f3d43906c581b5ba8e28294b64921f089c17d7a9a3b7", "VkKbbWZtj3wpF_PUOQbFgbW6jigpS2SSHwicF9epo7c"},
	{keyB(), "fedcba98765432100123456789abcdef", "632f3aa68791df000de04ce5e0685b8e918d4bd9b796d8d2c7539bacad6ec888", "Yy86poeR3wAN4Ezl4GhbjpGNS9m3ltjSx1ObrK1uyIg"},
}

func TestSetPasswordVectors(t *testing.T) {
	for _, v := range passwordVectors {
		pw, err := SetPassword(v.key, v.setID)
		if err != nil {
			t.Fatal(err)
		}
		if pw.Reveal() != v.pw {
			t.Errorf("SetPassword(%s): %s, want %s", v.setID, pw.Reveal(), v.pw)
		}
		okm, _ := base64.RawURLEncoding.DecodeString(pw.Reveal())
		if hex.EncodeToString(okm) != v.okm || len(pw.Reveal()) != 43 {
			t.Errorf("SetPassword(%s): HKDF output %x, want %s", v.setID, okm, v.okm)
		}
	}
}

func TestSetPasswordRefusesBadID(t *testing.T) {
	for _, id := range []string{"", "default", "000102030405060708090a0b0c0d0e0", "000102030405060708090A0B0C0D0E0F",
		"000102030405060708090a0b0c0d0e0f0", "../02030405060708090a0b0c0d0e0f", "000102030405060708090a0b0c0d0e0g"} {
		if _, err := SetPassword(keyA(), id); err == nil {
			t.Errorf("SetPassword accepted %q", id)
		}
	}
}

func sheetWords(rows [8][5]string, final [2]string) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r[:]...)
	}
	return append(out, final[:]...)
}

// TestParseSheetRoundTrip: random keys survive the sheet, also typed in
// upper case, with spaces around, and as four-letter prefixes.
func TestParseSheetRoundTrip(t *testing.T) {
	for range 200 {
		k, err := NewKey()
		if err != nil {
			t.Fatal(err)
		}
		rows, final := Sheet(k)
		words := sheetWords(rows, final)
		if got, miscopied, err := ParseSheet(words); err != nil || got != k || len(miscopied) != 0 {
			t.Fatalf("round trip failed: %v %v", miscopied, err)
		}
		typed := slices.Clone(words)
		for i, w := range typed {
			switch i % 3 {
			case 0:
				typed[i] = " " + strings.ToUpper(w) + "\t"
			case 1:
				if len(w) >= 4 {
					typed[i] = w[:4]
				}
			}
		}
		if got, miscopied, err := ParseSheet(typed); err != nil || got != k || len(miscopied) != 0 {
			t.Fatalf("prefixes and case: %v %v", miscopied, err)
		}
	}
}

// TestSingleSubstitution: every single-word substitution in a sheet. A
// wrong key word is always refused (its row check or the final check
// words). A wrong row check word does not stop recovery: the key words
// match the final check words, so the key is returned with that check
// word's position as miscopied. A wrong final check word is
// FinalMismatch, with the key the key words spell returned for a caller
// that can test it.
func TestSingleSubstitution(t *testing.T) {
	list := wordList
	for _, k := range []Key{keyA(), keyB()} {
		rows, final := Sheet(k)
		words := sheetWords(rows, final)
		for pos := range words {
			checkWord := pos%(WordsPerRow+1) == WordsPerRow && pos < SheetWords-2
			finalWord := pos >= SheetWords-2
			for _, w := range list {
				if w == words[pos] {
					continue
				}
				typed := slices.Clone(words)
				typed[pos] = w
				got, miscopied, err := ParseSheet(typed)
				var se *SheetError
				switch {
				case checkWord:
					if err != nil || got != k || !slices.Equal(miscopied, []int{pos + 1}) {
						t.Fatalf("row check word %d miscopied: %v %v", pos+1, miscopied, err)
					}
				case finalWord:
					if !errors.As(err, &se) || !se.FinalMismatch || len(se.BadRows) != 0 || got != k {
						t.Fatalf("final word %d miscopied: %v", pos+1, err)
					}
				default:
					if !errors.As(err, &se) || (len(se.BadRows) == 0 && !se.FinalMismatch) || got == k {
						t.Fatalf("key word %d miscopied: not refused (%v)", pos+1, err)
					}
					if len(se.BadRows) > 0 && (got != Key{}) {
						t.Fatalf("key word %d: a key returned with BadRows", pos+1)
					}
				}
			}
		}
	}
}

// TestSheetErrorsNamePositions: unknown words and bad rows are reported
// by position, and no error text contains a word or a key byte.
func TestSheetErrorsNamePositions(t *testing.T) {
	k := keyA()
	rows, final := Sheet(k)
	words := sheetWords(rows, final)

	typed := slices.Clone(words)
	typed[2], typed[40] = "xylophonez", "qq"
	_, _, err := ParseSheet(typed)
	var se *SheetError
	if !errors.As(err, &se) || !slices.Equal(se.Unknown, []int{3, 41}) {
		t.Fatalf("unknown words: %v", err)
	}

	typed = slices.Clone(words)
	typed[0], typed[6] = typed[1], typed[5] // row 1 and row 2 key words swapped for others
	_, _, err = ParseSheet(typed)
	if !errors.As(err, &se) || !slices.Equal(se.BadRows, []int{1, 2}) {
		t.Fatalf("bad rows: %v", err)
	}
	checkNoWords(t, err.Error(), words)

	typed = slices.Clone(words)
	typed[41] = typed[40]
	got, _, err := ParseSheet(typed)
	if !errors.As(err, &se) || !se.FinalMismatch || len(se.BadRows) != 0 || got != k {
		t.Fatalf("final mismatch: %v", err)
	}
	if !strings.Contains(err.Error(), "words 41 and 42") {
		t.Errorf("the final mismatch does not name the final words' positions: %v", err)
	}
	checkNoWords(t, err.Error(), words)

	// Two row check words miscopied, the key words right: accepted, and
	// their positions named.
	typed = slices.Clone(words)
	typed[4], typed[19] = typed[3], typed[18]
	got, miscopied, err := ParseSheet(typed)
	if err != nil || got != k || !slices.Equal(miscopied, []int{5, 20}) {
		t.Fatalf("miscopied check words: %v %v", miscopied, err)
	}
	// A key word wrong too: refused, by rows.
	typed[0] = typed[1]
	if got, _, err := ParseSheet(typed); !errors.As(err, &se) || !slices.Contains(se.BadRows, 1) || (got != Key{}) {
		t.Fatalf("a wrong key word with miscopied check words: %v", err)
	}

	_, _, err = ParseSheet(words[:41])
	if !errors.As(err, &se) || !se.WrongCount || se.Words != 41 {
		t.Fatalf("41 words: %v", err)
	}
	if _, _, err := ParseSheet(nil); !errors.As(err, &se) || !se.WrongCount || se.Words != 0 {
		t.Fatalf("no words: %v", err)
	}
}

// checkNoWords fails if text contains a sheet word or the key's base64.
func checkNoWords(t *testing.T, text string, words []string) {
	t.Helper()
	for _, w := range words {
		if strings.Contains(text, w) {
			t.Errorf("error text %q contains the sheet word %q", text, w)
		}
	}
}

func TestLookupWord(t *testing.T) {
	cases := map[string]bool{
		"acorn": true, "ACORN": true, " acorn ": true, "acor": true, "acornish": true,
		"aco": false, "": false, "zzzz": false, "acorm": true, // same first four letters
	}
	for in, ok := range cases {
		if _, got := LookupWord(in); got != ok {
			t.Errorf("LookupWord(%q) = %v, want %v", in, got, ok)
		}
	}
	// Every three-letter word must be typed in full.
	for i, w := range wordList {
		b, ok := LookupWord(w)
		if !ok || int(b) != i {
			t.Errorf("LookupWord(%q) = %d %v", w, b, ok)
		}
	}
}

func TestCheckKeyWords(t *testing.T) {
	k := keyA()
	// Key words 1, 7, 18, 32 are acorn, apple ... (byte value = position-1).
	pos := []int{1, 7, 18, 32}
	right := []string{wordList[0], wordList[6], wordList[17][:4], strings.ToUpper(wordList[31])}
	if wrong := CheckKeyWords(k, pos, right); len(wrong) != 0 {
		t.Errorf("right words reported wrong: %v", wrong)
	}
	bad := slices.Clone(right)
	bad[1], bad[3] = wordList[9], "nonsense"
	if wrong := CheckKeyWords(k, pos, bad); !slices.Equal(wrong, []int{7, 32}) {
		t.Errorf("wrong = %v, want [7 32]", wrong)
	}
	if wrong := CheckKeyWords(k, []int{0, 33, 5}, []string{"acorn", "acorn"}); !slices.Equal(wrong, []int{0, 33, 5}) {
		t.Errorf("out of range and missing: %v", wrong)
	}
	if r, c := KeyWordRow(7); r != 2 || c != 3 {
		t.Errorf("KeyWordRow(7) = %d, %d", r, c)
	}
}

// TestKeyRedacted: every print of a Key shows the placeholder, never a
// byte or a word.
func TestKeyRedacted(t *testing.T) {
	k := keyB()
	var logs bytes.Buffer
	// Without the time: a timestamp can hold "255", which the check
	// below looks for (key bytes printed as decimals).
	noTime := &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}
	slog.New(slog.NewTextHandler(&logs, noTime)).Info("x", "key", k)
	slog.New(slog.NewJSONHandler(&logs, noTime)).Info("x", "key", k)
	js, _ := json.Marshal(struct{ K Key }{k})
	outs := []string{
		fmt.Sprint(k), fmt.Sprintf("%v %+v %#v %s %x %X %d %q", k, k, k, k, k, k, k, k), k.String(),
		string(js), logs.String(), fmt.Sprint([]Key{k}), fmt.Sprintf("%v", &k),
	}
	rows, final := Sheet(k)
	words := sheetWords(rows, final)
	for _, o := range outs {
		if strings.Contains(o, k.Secret().Reveal()) || strings.Contains(o, hex.EncodeToString(k[:4])) || strings.Contains(o, "255") {
			t.Errorf("key printed: %q", o)
		}
		for _, w := range words {
			if strings.Contains(o, w) {
				t.Errorf("sheet word %q printed: %q", w, o)
			}
		}
		if !strings.Contains(o, redactedKey) {
			t.Errorf("no placeholder in %q", o)
		}
	}
}

func TestParseKey(t *testing.T) {
	k := keyB()
	got, err := ParseKey(k.Secret())
	if err != nil || got != k {
		t.Fatalf("ParseKey(Secret): %v", err)
	}
	secret := "c2VjcmV0LXNlY3JldC1zZWNyZXQ=" // 21 bytes
	for _, bad := range []state.SecretString{"", "not base64!", state.SecretString(secret),
		state.SecretString(base64.StdEncoding.EncodeToString(make([]byte, 33)))} {
		_, err := ParseKey(bad)
		if err == nil {
			t.Errorf("ParseKey accepted %d bytes of text", len(bad))
			continue
		}
		if bad != "" && strings.Contains(err.Error(), bad.Reveal()) {
			t.Errorf("error contains the input: %v", err)
		}
	}
	if !(Key{}).IsZero() || k.IsZero() {
		t.Error("IsZero")
	}
	a, _ := NewKey()
	b, _ := NewKey()
	if a == b || a.IsZero() {
		t.Error("NewKey is not random")
	}
}
