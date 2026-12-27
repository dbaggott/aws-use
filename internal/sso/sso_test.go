package sso

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// PKCE verifiers must be 43–128 chars from the unreserved URL-safe set; 32 random
// bytes base64url-encode (unpadded) to 43 chars.
func TestRandURLToken(t *testing.T) {
	a, err := randURLToken(32)
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 43 {
		t.Errorf("len = %d, want 43", len(a))
	}
	if strings.ContainsAny(a, "+/=") {
		t.Errorf("not url-safe / padded: %q", a)
	}
	if b, _ := randURLToken(32); a == b {
		t.Error("expected distinct tokens")
	}
}

// The token cache filename is sha1(sessionName) — this is the linchpin that
// makes the AWS CLI, the SDKs, and Terraform reuse the token we write. These
// expected hashes are the real files the AWS CLI produced for these sessions.
func TestCachePathMatchesAWSCLIScheme(t *testing.T) {
	cases := map[string]string{
		"dnbg":   "238e639be54a31b6c1da8ebc0cb100780e30dd9b.json",
		"qhcorp": "0d04fde4ec22b7ba0849223a8328ce76ae8372d5.json",
	}
	for session, want := range cases {
		if got := filepath.Base(cachePath(session)); got != want {
			t.Errorf("cachePath(%q) basename = %q, want %q", session, got, want)
		}
	}
}

func TestTokenExpiry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, present := TokenExpiry("dnbg"); present {
		t.Fatal("no token file yet")
	}
	exp := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	if err := writeToken("dnbg", cachedToken{AccessToken: "x", ExpiresAt: exp.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	got, present := TokenExpiry("dnbg")
	if !present || !got.Equal(exp) {
		t.Errorf("TokenExpiry = %v, %v; want %v, true", got, present, exp)
	}
}

func TestValidTokenAndWriteRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	if _, ok := ValidToken("dnbg"); ok {
		t.Fatal("expected no token before anything is written")
	}

	// A fresh token round-trips.
	if err := writeToken("dnbg", cachedToken{
		StartURL:    "https://example.awsapps.com/start",
		Region:      "us-west-2",
		AccessToken: "abc123",
		ExpiresAt:   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if tok, ok := ValidToken("dnbg"); !ok || tok != "abc123" {
		t.Fatalf("ValidToken = %q, %v; want abc123, true", tok, ok)
	}

	// An expired token is rejected.
	if err := writeToken("dnbg", cachedToken{
		AccessToken: "stale",
		ExpiresAt:   time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := ValidToken("dnbg"); ok {
		t.Error("expired token should be invalid")
	}

	// A token expiring within the 1-minute buffer is treated as invalid.
	if err := writeToken("dnbg", cachedToken{
		AccessToken: "expiring",
		ExpiresAt:   time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := ValidToken("dnbg"); ok {
		t.Error("token inside the expiry buffer should be invalid")
	}

	// Malformed JSON is rejected, not panicked on.
	if err := os.WriteFile(cachePath("dnbg"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ValidToken("dnbg"); ok {
		t.Error("malformed token file should be invalid")
	}
}

func callback(h http.Handler, query string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/callback?"+query, nil))
	return rec.Code
}

func TestCallbackIgnoresWrongState(t *testing.T) {
	results := make(chan callbackResult, 1)
	h := callbackHandler("acme", "good", results)

	for _, q := range []string{"state=bad&code=attacker", "state=bad&error=access_denied", "code=nostate"} {
		if got := callback(h, q); got != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", q, got)
		}
	}
	if len(results) != 0 {
		t.Fatal("a request with the wrong state reached the login")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/callback?state=good&code=real", nil))
	if body := rec.Body.String(); !strings.Contains(body, "<title>Signed in to acme ") {
		t.Errorf("success page = %q, want it to name the session", body)
	}
	if res := <-results; res.code != "real" || res.err != nil {
		t.Errorf("result = %+v, want code real", res)
	}
}

// The session name comes from the user's config and the error from the request,
// so neither may become markup.
func TestCallbackPageEscapes(t *testing.T) {
	const markup = "<script>x</script>"
	for _, q := range []string{"state=s&code=c", "state=s&error=" + url.QueryEscape(markup)} {
		rec := httptest.NewRecorder()
		callbackHandler(markup, "s", make(chan callbackResult, 1)).
			ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/callback?"+q, nil))
		body := rec.Body.String()
		if strings.Contains(body, markup) || !strings.Contains(body, "&lt;script&gt;") {
			t.Errorf("%s: page doesn't show the text escaped:\n%s", q, body)
		}
	}
}

// An error redirect without a state still ends the login, rather than leaving
// the user waiting out the timeout.
func TestCallbackReportsStatelessError(t *testing.T) {
	results := make(chan callbackResult, 1)
	callback(callbackHandler("acme", "good", results), "error=access_denied")
	if res := <-results; res.err == nil {
		t.Errorf("result = %+v, want an error", res)
	}
}

func TestCallbackKeepsFirstResult(t *testing.T) {
	results := make(chan callbackResult, 1)
	h := callbackHandler("acme", "s", results)
	done := make(chan struct{})
	go func() {
		callback(h, "state=s&code=first")
		for range 3 {
			callback(h, "state=s&error=e")
			callback(h, "state=s&code=later")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("repeated callbacks blocked the handler")
	}
	if res := <-results; res.code != "first" {
		t.Errorf("result = %+v, want the first code", res)
	}
}

func TestClientConfigRejectsNonRegions(t *testing.T) {
	if _, err := clientConfig("us-west-2"); err != nil {
		t.Errorf("clientConfig(us-west-2): %v", err)
	}
	for _, bad := range []string{"", "evil.com/#"} {
		if _, err := clientConfig(bad); err == nil {
			t.Errorf("clientConfig(%q) = nil error", bad)
		}
	}
}

func TestSilentTokenIgnoresAnotherPortalsToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := writeToken("acme", cachedToken{
		StartURL:    "https://acme.awsapps.com/start",
		Region:      "us-east-1",
		AccessToken: "abc123",
		ExpiresAt:   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if tok, src := SilentToken(ctx, "acme", "https://ACME.awsapps.com/start/#/", "us-east-1"); src != Cached || tok != "abc123" {
		t.Errorf("same portal: %q, %v", tok, src)
	}
	if tok, src := SilentToken(ctx, "acme", "https://d-123.portal.us-east-1.app.aws/start", "us-east-1"); src != NoToken || tok != "" {
		t.Errorf("another portal's token was used: %q, %v", tok, src)
	}
}

func TestNormalizeStartURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://acme.awsapps.com/start":            "https://acme.awsapps.com/start",
		" HTTPS://Acme.AwsApps.com/start/#/ ":       "https://acme.awsapps.com/start",
		"https://acme.awsapps.com/start?x=1":        "https://acme.awsapps.com/start",
		"https://d-1.portal.us-east-2.app.aws/":     "https://d-1.portal.us-east-2.app.aws",
		"https://d-1.portal.us-east-2.app.aws:443/": "https://d-1.portal.us-east-2.app.aws:443",
	} {
		if got, err := NormalizeStartURL(in); err != nil || got != want {
			t.Errorf("NormalizeStartURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"http://acme.awsapps.com/start", "acme.awsapps.com", "https://", "https://u:p@acme.awsapps.com/start"} {
		if _, err := NormalizeStartURL(bad); err == nil {
			t.Errorf("NormalizeStartURL(%q) accepted", bad)
		}
	}
	if !SameStartURL("https://acme.awsapps.com/start/", "https://acme.awsapps.com/start#/") || SameStartURL("https://acme.awsapps.com/start", "https://beta.awsapps.com/start") {
		t.Error("SameStartURL")
	}
}
