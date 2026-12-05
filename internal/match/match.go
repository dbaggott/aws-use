// Package match ranks items against a typed query. The command-line lookup and
// the interactive picker both use it, so the words you type mean the same thing
// in either place.
//
// An item is a list of fields (for a role: account name, account ID, role
// name). A query is split into words; an item matches when every word matches
// one of its fields, ignoring case. Each word is matched in one of these ways,
// best first:
//
//   - exact: the word is a whole field ("acme" for account acme);
//   - prefix: the field starts with the word ("prod" for production);
//   - word start: the word starts a word inside the field ("access" for
//     ReadOnlyAccess, "prod" for acme-production);
//   - substring: the word appears anywhere in the field;
//   - abbreviation: the word's letters appear in order, starting a field word
//     and either continuing inside that word or starting a later one ("prd" for
//     production, "roa" for ReadOnlyAccess). Letters scattered through the
//     middle of words are a weak match and do not count.
package match

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Tier is how strongly a whole query matches an item: the weakest way any of
// its words matched.
type Tier int

const (
	// Abbreviated: some word matched only as an abbreviation.
	Abbreviated Tier = iota + 1
	// MidWord: every word appears in a field as typed, some only inside a word
	// ("ad" in ReadOnlyAccess).
	MidWord
	// WordStart: every word starts a field or a word inside one ("ad" for
	// AdministratorAccess).
	WordStart
	// Exact: every word is a whole field.
	Exact
)

// Result is one matching item.
type Result struct {
	// Index is the item's position in the slice given to Rank.
	Index int
	Tier  Tier
	score int
}

// kind is how one query word matched one field, weakest first. Its value is the
// word's contribution to an item's score.
type kind int

const (
	noMatch kind = iota
	abbreviation
	substring
	wordStart
	prefix
	exact
)

func (k kind) tier() Tier {
	switch k {
	case exact:
		return Exact
	case prefix, wordStart:
		return WordStart
	case substring:
		return MidWord
	case abbreviation:
		return Abbreviated
	default:
		panic(fmt.Sprintf("match: no tier for kind %d", k))
	}
}

// Rank returns the items that match every word of query, strongest tier first,
// then highest score. Items that tie keep their order in items, so the caller's
// order (for example, the current role first) decides among equals and the list
// does not reshuffle as the query changes. An empty query matches every item at
// the Exact tier, in the caller's order.
func Rank(items [][]string, query string) []Result {
	words := strings.Fields(query)
	var out []Result
	for i, fields := range items {
		r := Result{Index: i, Tier: Exact}
		matched := true
		for _, w := range words {
			best := noMatch
			for _, f := range fields {
				best = max(best, matchWord(w, f))
			}
			if best == noMatch {
				matched = false
				break
			}
			r.Tier = min(r.Tier, best.tier())
			r.score += int(best)
		}
		if matched {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Tier != out[b].Tier {
			return out[a].Tier > out[b].Tier
		}
		return out[a].score > out[b].score
	})
	return out
}

// Unambiguous reports the one item that results name outright: the only result,
// or the only result in the strongest tier when that tier is not Abbreviated.
// An abbreviation is a guess at what was meant, so the best of several is not
// unambiguous and the caller should ask the user to confirm it; an abbreviation
// that is the only result of any tier leaves nothing else to pick.
func Unambiguous(results []Result) (int, bool) {
	switch {
	case len(results) == 0:
		return 0, false
	case len(results) == 1:
		return results[0].Index, true
	case results[0].Tier == Abbreviated, results[1].Tier == results[0].Tier:
		return 0, false
	}
	return results[0].Index, true
}

func matchWord(word, field string) kind {
	w := toLower([]rune(word))
	f := []rune(field)
	lower := toLower(f)
	if len(w) == 0 || len(w) > len(lower) {
		return noMatch
	}

	starts, words := wordBoundaries(f)
	best := noMatch
	for i := 0; i+len(w) <= len(lower); i++ {
		if !equalRunes(lower[i:i+len(w)], w) {
			continue
		}
		switch {
		case i == 0 && len(w) == len(lower):
			return exact
		case i == 0:
			best = max(best, prefix)
		case starts[i], !isAlnum(f[i]) && i+1 < len(f) && starts[i+1]:
			// A word that begins with a separator ("-prod") typed the boundary.
			best = max(best, wordStart)
		default:
			best = max(best, substring)
		}
	}
	if best != noMatch {
		return best
	}
	if abbreviates(alnum(w), lower, starts, words) {
		return abbreviation
	}
	return noMatch
}

// wordBoundaries splits a field into words: runs of letters or digits, broken at
// any other character, at a lower-to-upper case change (camelCase) and between
// letters and digits, and where an acronym gives way to a word (AWS|Power in
// AWSPowerUserAccess). starts[i] reports whether rune i begins a word; words[i]
// numbers the word rune i belongs to, or -1 for a separator.
func wordBoundaries(f []rune) (starts []bool, words []int) {
	starts = make([]bool, len(f))
	words = make([]int, len(f))
	n := -1
	for i, r := range f {
		if !isAlnum(r) {
			words[i] = -1
			continue
		}
		if i == 0 || !isAlnum(f[i-1]) ||
			unicode.IsLower(f[i-1]) && unicode.IsUpper(r) ||
			unicode.IsUpper(f[i-1]) && unicode.IsUpper(r) && i+1 < len(f) && unicode.IsLower(f[i+1]) ||
			unicode.IsDigit(f[i-1]) != unicode.IsDigit(r) {
			starts[i] = true
			n++
		}
		words[i] = n
	}
	return starts, words
}

// abbreviates reports whether w's runes appear in field in order, the first
// starting a field word and each later one either starting a later word or
// staying inside the word of the rune before it.
func abbreviates(w, field []rune, starts []bool, words []int) bool {
	if len(w) == 0 {
		return false
	}
	// failed[p][last+1] remembers that w[p:] cannot be placed after field[last].
	failed := make([][]bool, len(w))
	for p := range failed {
		failed[p] = make([]bool, len(field)+1)
	}
	var place func(p, last int) bool
	place = func(p, last int) bool {
		if p == len(w) {
			return true
		}
		if failed[p][last+1] {
			return false
		}
		for i := last + 1; i < len(field); i++ {
			if field[i] != w[p] {
				continue
			}
			if !starts[i] && (last < 0 || words[i] != words[last]) {
				continue
			}
			if place(p+1, i) {
				return true
			}
		}
		failed[p][last+1] = true
		return false
	}
	return place(0, -1)
}

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// alnum drops a word's separators, so "acme-prd" abbreviates acme-production the
// way "acme prd" would.
func alnum(w []rune) []rune {
	out := make([]rune, 0, len(w))
	for _, r := range w {
		if isAlnum(r) {
			out = append(out, r)
		}
	}
	return out
}

// toLower lowercases rune by rune, so positions in the result line up with the
// original's (its case changes are where camelCase words start).
func toLower(rs []rune) []rune {
	out := make([]rune, len(rs))
	for i, r := range rs {
		out[i] = unicode.ToLower(r)
	}
	return out
}

func equalRunes(a, b []rune) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
