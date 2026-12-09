package web

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Typing a recovery sheet back in (contracts §20.8, §19.2.3). The daemon
// checks the words; this file only gets them out of what was typed or
// pasted, and says the daemon's answer in the printed sheet's own terms.
//
// The daemon counts positions 1..42 in typing order (8 rows of 4 key
// words and a check word, then 2 final check words), which is right for
// the command line's sheet. The web sheet prints the 32 key words
// numbered 1..32 and the check words unnumbered, so a position is
// translated to "row 3, word 1 (key word 9)" or "the check word of row 3".

// sheetHeadings are the words of the printed sheet's table that are not
// sheet words ("Row", "Key words", "Check"); none is on the word list.
var sheetHeadings = map[string]bool{"row": true, "rows": true, "key": true, "words": true, "word": true, "check": true}

// sheetTokens returns the sheet words of a typed or pasted text: split at
// anything that is not a letter, without numbers and without the table's
// headings, so that the printed sheet can be typed with its numbering.
func sheetTokens(text string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if sheetHeadings[strings.ToLower(f)] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// sheetPlace names a sheet position (1..42) as the printed sheet shows it.
func sheetPlace(pos int) string {
	switch {
	case pos >= 1 && pos <= sheetRows*(keyPerRow+1):
		row, i := (pos-1)/(keyPerRow+1)+1, (pos-1)%(keyPerRow+1)
		if i == keyPerRow {
			return fmt.Sprintf("the check word of row %d", row)
		}
		return fmt.Sprintf("row %d, word %d (key word %d)", row, i+1, (row-1)*keyPerRow+i+1)
	case pos == sheetWords-1:
		return "the first check word at the end"
	case pos == sheetWords:
		return "the second check word at the end"
	}
	return "word " + strconv.Itoa(pos)
}

// Parts of household.SheetError's text (the web test checks them against
// the real type, so a change there fails here).
var (
	sheetUnknownRE = regexp.MustCompile(`words not on the list at positions ([0-9, ]+)`)
	sheetRowsRE    = regexp.MustCompile(`a word was copied wrong in rows ([0-9, ]+) \(their check words do not match\)`)
	sheetFinalRE   = regexp.MustCompile(`the final check words \(words \d+ and \d+\) do not match: check those two first`)
)

// ints parses "3, 11, 36".
func ints(s string) []int {
	var out []int
	for _, f := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(f)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// listWords joins phrases with commas and "and".
func listWords(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], "; ") + "; and " + xs[len(xs)-1]
}

// explainSheetError rewrites the daemon's sheet error in the printed
// sheet's terms. Text it does not know is returned as it is.
func explainSheetError(msg string) string {
	msg = sheetUnknownRE.ReplaceAllStringFunc(msg, func(m string) string {
		var places []string
		for _, p := range ints(sheetUnknownRE.FindStringSubmatch(m)[1]) {
			places = append(places, sheetPlace(p))
		}
		if len(places) == 1 {
			return "this word is not on the word list: " + places[0]
		}
		return "these words are not on the word list: " + listWords(places)
	})
	msg = sheetRowsRE.ReplaceAllStringFunc(msg, func(m string) string {
		rows := ints(sheetRowsRE.FindStringSubmatch(m)[1])
		if len(rows) == 1 {
			return fmt.Sprintf("a word was copied wrong in row %d (its check word does not match)", rows[0])
		}
		strs := make([]string, len(rows))
		for i, r := range rows {
			strs[i] = strconv.Itoa(r)
		}
		return "a word was copied wrong in rows " + strings.Join(strs, ", ") + " (their check words do not match)"
	})
	msg = sheetFinalRE.ReplaceAllString(msg, "the two check words at the end of the sheet do not match: check those two first")
	msg = strings.TrimPrefix(msg, "recovery sheet: ")
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	return msg
}

// importNotice is the note after an import whose key is right but whose
// check words were copied wrong (the daemon's notice names CLI positions
// and commands).
func importNotice(miscopied []int, daemonNotice string) string {
	if len(miscopied) == 0 {
		if daemonNotice == "" {
			return ""
		}
		// The daemon tried the key on a friend's copy: one of the two
		// final check words was copied wrong.
		return "The key is right (it opens your backups on a friend's server), but one of the two check words at the end of your sheet was copied wrong. Show and print the sheet again."
	}
	var places []string
	for _, p := range miscopied {
		places = append(places, sheetPlace(p))
	}
	return "The key is right, but " + listWords(places) + " was copied wrong on your sheet. Show and print the sheet again."
}
