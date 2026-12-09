package household

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/backupwithfriends/bwf/internal/pairing"
)

// The recovery sheet, format 1 (contracts §19.2.3): the 32 key bytes as
// words of the pairing word list (word i encodes byte value i), printed in
// 8 rows of 4, each row ending in a check word, then two final check
// words; 42 words in all.
//
// The check words are integrity checks against transcription errors, not
// cryptography: a wrong key word is located to its row by the row's check
// word, and caught by the final check words, which cover the whole key
// (a wrong key word that still matches them is 1 in 65536). SHA-256 is
// used because it is already there.
//
// The key words decide, not the check words: a sheet whose 32 key words
// match the final check words is accepted even when row check words do
// not match (they were copied wrong; ParseSheet names their positions).
// A sheet confirmed by typing key words (CheckKeyWords) therefore stays
// usable with a miscopied row check word.
const (
	SheetFormat   = 1
	SheetRows     = 8                             // SheetRows*WordsPerRow == KeySize (a test checks)
	WordsPerRow   = 4                             // key words per row
	SheetWords    = SheetRows*(WordsPerRow+1) + 2 // 42
	rowCheckLabel = "bwf/v1/recovery-row"         // + 0-based row index byte + the row's 4 key bytes
	finalLabel    = "bwf/v1/recovery-check"       // + the 32 key bytes
	minPrefix     = 4                             // letters that identify a word (contracts §2.3)
)

// wordList is the pairing word list, read once.
var wordList = pairing.WordList()

// wordIndex maps each list word to its byte value, and prefixIndex each
// list word of at least four letters by its first four letters (unique by
// the §2.3 rules, which a pairing test checks).
var wordIndex, prefixIndex = func() (map[string]byte, map[string]byte) {
	full := make(map[string]byte, len(wordList))
	pre := make(map[string]byte, len(wordList))
	for i, w := range wordList {
		full[w] = byte(i)
		if len(w) >= minPrefix {
			pre[w[:minPrefix]] = byte(i)
		}
	}
	return full, pre
}()

// rowCheck returns the check byte of row r (0-based).
func rowCheck(k Key, r int) byte {
	h := sha256.New()
	h.Write([]byte(rowCheckLabel))
	h.Write([]byte{byte(r)})
	h.Write(k[r*WordsPerRow : (r+1)*WordsPerRow])
	return h.Sum(nil)[0]
}

// finalCheck returns the two final check bytes.
func finalCheck(k Key) [2]byte {
	h := sha256.New()
	h.Write([]byte(finalLabel))
	h.Write(k[:])
	sum := h.Sum(nil)
	return [2]byte{sum[0], sum[1]}
}

// Sheet returns the recovery sheet's words: 8 rows of 4 key words and the
// row's check word, and the 2 final check words.
//
// WARNING: these words are the key itself. They go only into the answer
// of POST /v1/recovery/sheet, never into a log, event or error.
func Sheet(k Key) (rows [SheetRows][WordsPerRow + 1]string, final [2]string) {
	for r := range SheetRows {
		for i := range WordsPerRow {
			rows[r][i] = wordList[k[r*WordsPerRow+i]]
		}
		rows[r][WordsPerRow] = wordList[rowCheck(k, r)]
	}
	fc := finalCheck(k)
	final = [2]string{wordList[fc[0]], wordList[fc[1]]}
	return rows, final
}

// SheetError says what is wrong with a typed sheet. It names positions and
// rows only, never a word: the words are the key.
type SheetError struct {
	// WrongCount: the sheet does not have exactly SheetWords words; Words
	// is the number given, and the other fields are empty.
	WrongCount bool
	Words      int
	// Unknown lists the word positions (1..42, in sheet order) that are
	// not on the word list.
	Unknown []int
	// BadRows lists the rows (1..8) whose check word does not match, when
	// the final check words do not match either: a key word in one of
	// these rows, or the row's check word, was copied wrong.
	BadRows []int
	// FinalMismatch: every row checks, but the final check words
	// (positions 41 and 42) do not. Most likely one of those two was
	// copied wrong; otherwise a key word slipped past its row check.
	FinalMismatch bool
}

func (e *SheetError) Error() string {
	var parts []string
	if e.WrongCount {
		return fmt.Sprintf("the recovery sheet has %d words, not %d", e.Words, SheetWords)
	}
	if len(e.Unknown) > 0 {
		parts = append(parts, "words not on the list at positions "+joinInts(e.Unknown))
	}
	if len(e.BadRows) > 0 {
		parts = append(parts, "a word was copied wrong in rows "+joinInts(e.BadRows)+" (their check words do not match)")
	}
	if e.FinalMismatch {
		parts = append(parts, fmt.Sprintf("the final check words (words %d and %d) do not match: check those two first; if they are right, a key word was copied wrong", SheetWords-1, SheetWords))
	}
	if len(parts) == 0 {
		return "the recovery sheet is not valid"
	}
	return "recovery sheet: " + strings.Join(parts, "; ")
}

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = fmt.Sprint(x)
	}
	return strings.Join(s, ", ")
}

// LookupWord returns the byte value of a typed word: lowercased and
// trimmed, it must equal a list word or, when it has at least four
// letters, share its first four letters with one (contracts §19.2.3).
func LookupWord(typed string) (byte, bool) {
	w := strings.ToLower(strings.TrimSpace(typed))
	if b, ok := wordIndex[w]; ok {
		return b, true
	}
	if len(w) >= minPrefix {
		if b, ok := prefixIndex[w[:minPrefix]]; ok {
			return b, true
		}
	}
	return 0, false
}

// ParseSheet parses the 42 words of a sheet, in sheet order, and checks
// them (contracts §19.2.3).
//
// The key words decide. When the final check words match the 32 key
// words, the key is returned even if row check words do not match:
// those were copied wrong, and miscopied lists their positions (1..42),
// for the caller to report. (A wrong key word that still matches the
// final check words is 1 in 65536; restic then refuses the derived
// password, so nothing is read with a wrong key.)
//
// Otherwise err is a *SheetError: Unknown for words not on the list;
// BadRows when rows do not check either (a word in those rows is wrong);
// FinalMismatch when every row checks but the final words do not. With
// FinalMismatch alone, k is still the key the key words spell, for a
// caller that can test it against a repository (S2's recovery import);
// for every other error k is zero. Errors name positions and rows only,
// never words.
func ParseSheet(words []string) (k Key, miscopied []int, err error) {
	if len(words) != SheetWords {
		return Key{}, nil, &SheetError{WrongCount: true, Words: len(words)}
	}
	var se SheetError
	vals := make([]byte, SheetWords)
	for i, w := range words {
		b, ok := LookupWord(w)
		if !ok {
			se.Unknown = append(se.Unknown, i+1)
		}
		vals[i] = b
	}
	if len(se.Unknown) > 0 {
		return Key{}, nil, &se
	}
	for r := range SheetRows {
		base := r * (WordsPerRow + 1)
		copy(k[r*WordsPerRow:(r+1)*WordsPerRow], vals[base:base+WordsPerRow])
	}
	var badChecks []int // positions of row check words that do not match
	for r := range SheetRows {
		pos := r*(WordsPerRow+1) + WordsPerRow // 0-based
		if vals[pos] != rowCheck(k, r) {
			se.BadRows = append(se.BadRows, r+1)
			badChecks = append(badChecks, pos+1)
		}
	}
	fc := finalCheck(k)
	if vals[SheetWords-2] == fc[0] && vals[SheetWords-1] == fc[1] {
		return k, badChecks, nil
	}
	if len(se.BadRows) > 0 {
		return Key{}, nil, &se
	}
	se.FinalMismatch = true
	return k, nil, &se
}

// KeyWordRow returns the sheet row (1..8) and the place in it (1..4) of
// key word n (1..32), for prompts such as "Word 7 (row 2, word 3)".
func KeyWordRow(n int) (row, col int) {
	return (n-1)/WordsPerRow + 1, (n-1)%WordsPerRow + 1
}

// CheckKeyWords compares typed key words with k. positions are key-word
// numbers (1..32) and typed[i] is the word typed for positions[i]; matching
// is as in ParseSheet. It returns the positions typed wrong (also those
// out of range, and those without a typed word), in the order given.
func CheckKeyWords(k Key, positions []int, typed []string) (wrong []int) {
	for i, p := range positions {
		if p < 1 || p > KeySize || i >= len(typed) {
			wrong = append(wrong, p)
			continue
		}
		if b, ok := LookupWord(typed[i]); !ok || b != k[p-1] {
			wrong = append(wrong, p)
		}
	}
	return wrong
}
