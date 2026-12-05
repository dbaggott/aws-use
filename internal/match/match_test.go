package match

import (
	"reflect"
	"testing"
)

func TestMatchWord(t *testing.T) {
	cases := []struct {
		word, field string
		want        kind
	}{
		{"acme", "acme", exact},
		{"ACME", "acme", exact},
		{"prod", "production", prefix},
		{"admin", "AdministratorAccess", prefix},
		{"access", "ReadOnlyAccess", wordStart},
		{"prod", "acme-production", wordStart},
		{"9012", "123456789012", substring},
		{"duct", "acme-production", substring},
		{"-prod", "acme-production", wordStart},
		{"-duct", "acme-production", noMatch},
		{"prd", "production", abbreviation},
		{"mgmt", "dnbg-management", abbreviation},
		{"roa", "ReadOnlyAccess", abbreviation},
		{"acme-prd", "acme-production", abbreviation},
		{"prod", "platform-reporting-ops-dev", abbreviation},
		// The first letter must start a word: an "a" is found at the start of
		// acme, but "d" only fits at the start of admin, so the match has to begin
		// there.
		{"ad", "acme-admin", wordStart},
		{"aad", "acme-admin", abbreviation},
		// Identity Center's AWS-managed permission sets lead with an acronym.
		{"aws", "AWSPowerUserAccess", prefix},
		{"power", "AWSPowerUserAccess", wordStart},
		{"admin", "AWSAdministratorAccess", wordStart},
		{"pua", "AWSPowerUserAccess", abbreviation},
		{"roa", "AWSReadOnlyAccess", abbreviation},
		{"ec2", "EC2FullAccess", prefix},
		// Scattered through the middle of words: too weak to count.
		{"rdn", "ReadOnlyAccess", noMatch},
		{"oc", "production", noMatch},
		{"xyz", "acme-production", noMatch},
		{"productions", "production", noMatch},
	}
	for _, c := range cases {
		if got := matchWord(c.word, c.field); got != c.want {
			t.Errorf("matchWord(%q, %q) = %d, want %d", c.word, c.field, got, c.want)
		}
	}
}

func indexes(rs []Result) []int {
	out := make([]int, len(rs))
	for i, r := range rs {
		out[i] = r.Index
	}
	return out
}

var roles = [][]string{
	{"acme", "111111111111", "AdministratorAccess"},            // 0
	{"acme", "111111111111", "ReadOnlyAccess"},                 // 1
	{"acme-production", "222222222222", "AdministratorAccess"}, // 2
	{"acme-production", "222222222222", "ReadOnlyAccess"},      // 3
	{"acme-staging", "333333333333", "PowerUserAccess"},        // 4
}

func TestRank(t *testing.T) {
	cases := []struct {
		query string
		want  []int
	}{
		// Every word must match some field, in any order.
		{"prod admin", []int{2}},
		{"admin prod", []int{2}},
		{"production readonly", []int{3}},
		{"222222222222", []int{2, 3}},
		// An exact field outranks a word start, which outranks a substring; ties
		// keep the caller's order.
		{"acme", []int{0, 1, 2, 3, 4}},
		{"access", []int{0, 1, 2, 3, 4}},
		{"poweruser", []int{4}},
		// Words matched as typed come before abbreviations.
		{"stg", []int{4}},
		{"pua", []int{4}},
		{"nomatch", []int{}},
	}
	for _, c := range cases {
		if got := indexes(Rank(roles, c.query)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Rank(%q) = %v, want %v", c.query, got, c.want)
		}
	}
}

func TestRankOrdersByStrength(t *testing.T) {
	items := [][]string{
		{"data-production"}, // abbreviation
		{"prd"},             // exact
		{"prdx"},            // prefix
		{"x-prd"},           // word start
		{"xprd"},            // substring
	}
	got := Rank(items, "prd")
	if want := []int{1, 2, 3, 4, 0}; !reflect.DeepEqual(indexes(got), want) {
		t.Errorf("order = %v, want %v", indexes(got), want)
	}
	tiers := []Tier{Exact, WordStart, WordStart, MidWord, Abbreviated}
	for i, r := range got {
		if r.Tier != tiers[i] {
			t.Errorf("result %d tier = %d, want %d", i, r.Tier, tiers[i])
		}
	}
}

func TestRankEmptyQueryKeepsOrder(t *testing.T) {
	for _, q := range []string{"", "   "} {
		got := Rank(roles, q)
		if want := []int{0, 1, 2, 3, 4}; !reflect.DeepEqual(indexes(got), want) {
			t.Errorf("Rank(%q) = %v, want %v", q, indexes(got), want)
		}
		for _, r := range got {
			if r.Tier != Exact {
				t.Errorf("Rank(%q): tier %d, want Exact", q, r.Tier)
			}
		}
	}
}

func TestUnambiguous(t *testing.T) {
	cases := []struct {
		items  [][]string
		query  string
		want   int
		wantOK bool
	}{
		// A unique word-start match is unambiguous.
		{[][]string{{"acme-production"}, {"acme-staging"}}, "prod", 0, true},
		// So is a unique mid-word match.
		{[][]string{{"acme-production"}, {"acme-staging"}}, "duct", 0, true},
		// Two word-start matches are not.
		{[][]string{{"acme-production"}, {"acme-staging"}}, "acme", 0, false},
		// A word-start match wins over mid-word matches of the same word: "ad"
		// starts AdministratorAccess but is only inside ReadOnlyAccess.
		{[][]string{{"AdministratorAccess"}, {"ReadOnlyAccess"}}, "ad", 0, true},
		{[][]string{{"dnbg-production", "AdministratorAccess"}, {"dnbg-production", "ReadOnlyAccess"}}, "pr ad", 0, true},
		// An exact match wins over mid-word matches of the same word.
		{[][]string{{"ReadOnlyAccess"}, {"ad"}}, "ad", 1, true},
		// Two mid-word matches are ambiguous.
		{[][]string{{"ReadOnlyAccess"}, {"LoadBalancer"}}, "ad", 0, false},
		// An exact match wins over word-start matches of the same word.
		{[][]string{{"acme-production"}, {"acme"}}, "acme", 1, true},
		// A unique word-start match wins over abbreviations of the same word.
		{[][]string{{"platform-reporting-ops-dev"}, {"acme-production"}}, "prod", 1, true},
		// An abbreviation that is the only result is unambiguous.
		{[][]string{{"acme-production"}, {"acme-staging"}}, "prd", 0, true},
		// The best of several abbreviations is not: the user confirms it.
		{[][]string{{"acme-production"}, {"platform-reporting-ops-dev"}}, "prd", 0, false},
		// A single item with no query is.
		{[][]string{{"only"}}, "", 0, true},
		{nil, "x", 0, false},
	}
	for _, c := range cases {
		got, ok := Unambiguous(Rank(c.items, c.query))
		if ok != c.wantOK || (ok && got != c.want) {
			t.Errorf("Unambiguous(%v, %q) = %d, %v; want %d, %v", c.items, c.query, got, ok, c.want, c.wantOK)
		}
	}
}
