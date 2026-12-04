// Package region validates AWS region codes before they are built into a URL.
package region

import (
	"fmt"
	"regexp"
)

// codeRe is the shape of every AWS region code (us-east-1, ap-southeast-3,
// us-gov-west-1, cn-north-1). Allowlisting the shape rather than escaping is
// required because a region lands in a URL's host, where a percent-escape is
// not valid syntax.
var codeRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// Validate returns an error unless s has the shape of an AWS region code.
func Validate(s string) error {
	if !codeRe.MatchString(s) {
		return fmt.Errorf("%q is not a region code (expected something like us-east-1)", s)
	}
	return nil
}
