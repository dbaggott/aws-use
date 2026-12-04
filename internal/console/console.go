// Package console builds AWS access portal shortcut links — the URLs that sign
// you in to the AWS Management Console as a specific account/permission set.
//
// A shortcut link is just the session's `sso_start_url` with `/#/console?…`
// appended, so building one needs nothing but ~/.aws/config: no credentials, no
// API call, no valid SSO token. The portal resolves the account/role against the
// browser's own session (prompting for sign-in if there isn't one).
//
// Deliberately not the alternative: fetching credentials with
// sso:GetRoleCredentials and trading them for a signin token at
// signin.aws.amazon.com/federation. That works too, but it materializes real
// credentials and puts a signin token in a URL — a poor trade for a tool whose
// whole design is to select an account/role without ever assuming it.
package console

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/dbaggott/aws-use/internal/region"
)

// URL returns the access portal shortcut link that opens the console for the
// given account and permission set.
//
// startURL is the session's sso_start_url. destination is optional: an absolute
// console URL to land on. When it is empty the portal picks the destination
// itself — the permission set's admin-configured relay state if there is one,
// else the console home the browser last used.
func URL(startURL, accountID, roleName, destination string) (string, error) {
	portal, err := portalBase(startURL)
	if err != nil {
		return "", err
	}
	if accountID == "" || roleName == "" {
		return "", fmt.Errorf("need both an account id and a role name (got %q / %q)", accountID, roleName)
	}

	q := url.Values{
		"account_id": {accountID},
		"role_name":  {roleName},
	}
	if destination != "" {
		if err := validateDestination(destination); err != nil {
			return "", err
		}
		q.Set("destination", destination)
	}
	// The parameters live in the fragment, not the query string: the portal is a
	// single-page app that parses `#/console?…` client-side. Encode() still gives
	// the right escaping (AWS requires every value URL-encoded) and orders keys
	// deterministically, which keeps the URL stable enough to test and bookmark.
	return portal + "/#/console?" + q.Encode(), nil
}

// RegionHome is the console home page for a region — the destination used when
// the caller asks for a region but no specific page. It is on the console host
// of the region's partition, and a region in no partition aws-use knows a
// console host for is an error, never a commercial URL.
func RegionHome(r string) (string, error) {
	if err := region.Validate(r); err != nil {
		return "", err
	}
	for _, p := range partitions {
		if !p.regions.MatchString(r) {
			continue
		}
		host := p.consoleHost
		if p.regionalHost {
			host = r + "." + host
		}
		return fmt.Sprintf("https://%s/console/home?region=%s", host, r), nil
	}
	return "", fmt.Errorf("region %q matches no partition aws-use knows a console host for, so it cannot build a console URL there (is it misspelled?)", r)
}

// portalBase validates that startURL is an access portal URL a shortcut link can
// extend, and returns it without a trailing slash.
//
// The check is deliberately shape-based rather than a host allowlist: the portal
// has several documented forms — `https://<alias>.awsapps.com/start`, the
// dual-stack `https://<instance>.portal.<region>.app.aws`, and the GovCloud
// `.../directory/<alias>` — and all of them are extended the same way. Anything
// carrying its own query or fragment isn't a portal root, and appending
// `/#/console?…` to it would silently produce a URL that goes nowhere useful.
func portalBase(startURL string) (string, error) {
	s := strings.TrimSpace(startURL)
	if s == "" {
		return "", fmt.Errorf("no sso_start_url configured")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("sso_start_url %q is not a URL: %w", startURL, err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("sso_start_url %q is not an https URL", startURL)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("sso_start_url %q has a query or fragment, so it is not an access portal URL", startURL)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// partition is an AWS partition whose console aws-use can link to: the regions
// in it, and its console host.
type partition struct {
	name    string
	regions *regexp.Regexp
	// consoleHost is the console's host, which a destination may be on itself or
	// as a subdomain of it, such as `us-west-2.console.aws.amazon.com`.
	consoleHost string
	// regionalHost puts a region's console home on `<region>.<consoleHost>`
	// rather than on consoleHost itself.
	regionalHost bool
}

// partitions is the one list of console hosts: RegionHome picks a region's host
// from it, and validateDestination accepts a destination only on one of them.
//
// Each regions pattern is the partition's `regionRegex` in `partitions.json`
// from aws-sdk-go-v2's internal/endpoints/awsrulesfn, copied from the module at
// v1.48.0 (not necessarily the version go.mod requires) because that package is
// internal. Partitions the SDK lists that are not here
// (aws-eusc and the aws-iso* partitions) have no console host aws-use can cite,
// so their regions take RegionHome's error path. A region matching none of the
// patterns, including a prefix AWS adds later, does too: only the aws pattern
// reaches the commercial host.
//
// Add a host only once AWS docs, or a recorded test against a real portal, show
// the portal accepts it as a destination. Some console pages live on other
// hosts (such as `lightsail.aws.amazon.com`), and they are rejected on purpose
// until then.
var partitions = []partition{
	{
		name:    "aws",
		regions: regexp.MustCompile(`^(us|eu|ap|sa|ca|me|af|il|mx)\-\w+\-\d+$`),
		// The shortcut-link docs use console.aws.amazon.com as a destination:
		// https://docs.aws.amazon.com/singlesignon/latest/userguide/createshortcutlink.html
		// That page and the console guide's own pages show only the bare host,
		// so the regional form `<region>.console.aws.amazon.com` rests on use,
		// not on an AWS doc.
		consoleHost:  "console.aws.amazon.com",
		regionalHost: true,
	},
	{
		name:    "aws-us-gov",
		regions: regexp.MustCompile(`^us\-gov\-\w+\-\d+$`),
		// The GovCloud examples on the same shortcut-link page use the bare
		// console.amazonaws-us-gov.com as a destination, as does the GovCloud
		// user guide's console page; neither shows a region-prefixed form:
		// https://docs.aws.amazon.com/govcloud-us/latest/UserGuide/govcloud-console.html
		consoleHost: "console.amazonaws-us-gov.com",
	},
	{
		name:    "aws-cn",
		regions: regexp.MustCompile(`^cn\-\w+\-\d+$`),
		// The China shortcut-link page uses console.amazonaws.cn as a destination,
		// with no region-prefixed form:
		// https://docs.amazonaws.cn/en_us/singlesignon/latest/userguide/createshortcutlink.html
		consoleHost: "console.amazonaws.cn",
	},
}

// Hosts returns the console hosts a destination may be on, itself or as a
// subdomain.
func Hosts() []string {
	hosts := make([]string, len(partitions))
	for i, p := range partitions {
		hosts[i] = p.consoleHost
	}
	return hosts
}

// validateDestination accepts only an https URL on a console host, so a
// shortcut link built from the user's portal cannot redirect off AWS.
func validateDestination(destination string) error {
	u, err := url.Parse(destination)
	if err != nil {
		return fmt.Errorf("destination %q is not a URL: %w", destination, err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("destination %q must be an absolute https console URL", destination)
	}
	if u.User != nil {
		return fmt.Errorf("destination %q must not carry a user name or password", destination)
	}
	if u.Port() == "" && isConsoleHost(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("destination %q must be on an AWS console host: %s, or a subdomain of one",
		destination, strings.Join(Hosts(), ", "))
}

func isConsoleHost(host string) bool {
	host = strings.ToLower(host)
	for _, p := range partitions {
		if h := p.consoleHost; host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}
