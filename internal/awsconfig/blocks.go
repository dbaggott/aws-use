package awsconfig

import (
	"strings"

	"gopkg.in/ini.v1"
)

// A blockKind reads the name of the block of its kind that a section is, and
// whether the section is one.
type blockKind func(sec *ini.Section) (string, bool)

// ssoSessionBlock is an [sso-session NAME] block.
func ssoSessionBlock(sec *ini.Section) (string, bool) {
	return headerName(sec.Name(), "sso-session")
}

// profileBlock is a [profile NAME] block, or [default], the AWS CLI's profile
// "default".
func profileBlock(sec *ini.Section) (string, bool) {
	if sec.Name() == "default" {
		return "default", true
	}
	return headerName(sec.Name(), "profile")
}

// managedProfileBlock is a profile block `aws-use sync` owns.
func managedProfileBlock(sec *ini.Section) (string, bool) {
	name, ok := profileBlock(sec)
	return name, ok && isManaged(sec)
}

// headerName reads a section header the way botocore does: a header that
// starts with kind, and splits into exactly two shell words, names the block
// in its second word. So "profile  dev ", "profile\tdev" and `profile "dev"`
// all name profile dev.
func headerName(header, kind string) (string, bool) {
	if !strings.HasPrefix(header, kind) {
		return "", false
	}
	words, ok := shellWords(header)
	if !ok || len(words) != 2 {
		return "", false
	}
	return words[1], true
}

// shellWords splits s into words as Python's shlex.split does. It fails where
// shlex.split raises: on an unclosed quote or a trailing backslash.
func shellWords(s string) ([]string, bool) {
	var words []string
	var word strings.Builder
	inWord, escaped := false, false
	var quote byte
	// Every byte shlex treats specially is ASCII, so the rest pass through
	// as they are, valid UTF-8 or not.
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			// Inside double quotes a backslash escapes only " and \.
			if quote == '"' && c != '"' && c != '\\' {
				word.WriteByte('\\')
			}
			word.WriteByte(c)
			escaped = false
		case c == '\\' && quote != '\'':
			escaped, inWord = true, true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote, inWord = c, true
		case strings.IndexByte(" \t\r\n", c) >= 0:
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 || escaped {
		return nil, false
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, true
}

type block struct {
	name string
	sec  *ini.Section
}

// blocks returns f's blocks of a kind in file order, as the AWS CLI reads them:
// of two sections naming the same block, only the later one counts.
func blocks(f *ini.File, kind blockKind) []block {
	last := map[string]*ini.Section{}
	for _, sec := range f.Sections() {
		if name, ok := kind(sec); ok {
			last[name] = sec
		}
	}
	var out []block
	for _, sec := range f.Sections() {
		if name, ok := kind(sec); ok && last[name] == sec {
			out = append(out, block{name, sec})
		}
	}
	return out
}

// lookup returns the section the AWS CLI reads as the named block of a kind,
// or nil.
func lookup(f *ini.File, kind blockKind, name string) *ini.Section {
	secs := f.Sections()
	for i := len(secs) - 1; i >= 0; i-- {
		if n, ok := kind(secs[i]); ok && n == name {
			return secs[i]
		}
	}
	return nil
}

// deleteBlock deletes every section of a kind naming the block, so that none
// of that kind it shadowed takes its place, and reports whether there was one.
func deleteBlock(f *ini.File, kind blockKind, name string) bool {
	found := false
	for _, sec := range f.Sections() {
		if n, ok := kind(sec); ok && n == name {
			f.DeleteSection(sec.Name())
			found = true
		}
	}
	return found
}
