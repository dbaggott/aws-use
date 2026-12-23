// Package credsd is a client of the AWS credential daemon, which can keep an
// SSO sign-in sealed instead of in a file under ~/.aws. It speaks the daemon's
// line-delimited JSON-RPC 2.0 over a Unix socket.
package credsd

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// protocol is the wire revision this client speaks, as system/health reports it.
const protocol = 1

// Timeouts for calls whose context has no deadline. A sign-in waits on a
// person, for a little longer than the daemon itself does.
const (
	healthTimeout = 2 * time.Second
	callTimeout   = time.Minute
	signInTimeout = 6 * time.Minute
)

// maxLine is the longest line the daemon sends.
const maxLine = 1 << 20

// ErrUnavailable is Connect's error when no daemon answers at the socket.
var ErrUnavailable = errors.New("credsd is not available")

// ErrUnsupported is Connect's error when a daemon answers in a protocol this
// client doesn't know.
var ErrUnsupported = errors.New("this version of credsd is not supported; try upgrading aws-use")

// The error codes callers act on. Any other is a plain failure.
const (
	CodeNotFound         = "CREDENTIAL_NOT_FOUND"
	CodeReauthRequired   = "REAUTH_REQUIRED"
	CodeApprovalRequired = "APPROVAL_REQUIRED"
	CodeProviderRefused  = "PROVIDER_REFUSED"
	CodeUnavailable      = "PROVIDER_UNAVAILABLE"
	CodeRoleNotAllowed   = "ROLE_NOT_ALLOWED"
	CodeAuthTimeout      = "AUTH_TIMEOUT"
	CodeAuthCancelled    = "AUTH_CANCELLED"
)

// Error is a failure the daemon reported.
type Error struct {
	Code    string
	Message string
	// Remediation is the command the daemon says fixes it, or empty.
	Remediation string
}

func (e *Error) Error() string {
	if e.Remediation == "" {
		return "credsd: " + e.Message
	}
	return fmt.Sprintf("credsd: %s (to fix: %s)", e.Message, e.Remediation)
}

// HasCode reports whether err is a daemon Error with the code.
func HasCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// SocketPath is where the AWS CLI and SDKs look for the daemon, and nowhere
// else: AWS_CREDENTIAL_DAEMON_SOCKET when it is an absolute path, or else
// ~/.aws/credential-daemon.sock, a link the daemon's setup makes.
func SocketPath() string {
	if p := os.Getenv("AWS_CREDENTIAL_DAEMON_SOCKET"); filepath.IsAbs(p) {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".aws", "credential-daemon.sock")
}

// Client calls the daemon, on a connection per call.
type Client struct{ socket string }

// Connect returns a client once a daemon that speaks protocol has answered. Its
// error is ErrUnavailable or ErrUnsupported.
func Connect(ctx context.Context) (*Client, error) {
	socket, err := checkSocket(SocketPath())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	c := &Client{socket: socket}
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	var health struct {
		Protocol int `json:"protocol"`
	}
	if err := c.call(ctx, "system/health", nil, &health, nil); err != nil {
		return nil, fmt.Errorf("%w at %s", ErrUnavailable, c.socket)
	}
	if health.Protocol != protocol {
		return nil, ErrUnsupported
	}
	return c, nil
}

// Role is an account/role pair.
type Role struct {
	AccountID string `json:"account_id"`
	RoleName  string `json:"role_name"`
}

// Credential is one row of the daemon's list.
type Credential struct {
	Name   string `json:"credential"`
	Source string `json:"source"`
	Status string `json:"status"`
}

// SourceSSO is the Source of an IAM Identity Center sign-in.
const SourceSSO = "aws_idc_sso"

// Find returns the named credential's row, or nil if the daemon has none.
func (c *Client) Find(ctx context.Context, name string) (*Credential, error) {
	var out struct {
		Credentials []Credential `json:"credentials"`
	}
	if err := c.call(ctx, "credential/list", nil, &out, nil); err != nil {
		return nil, err
	}
	for _, r := range out.Credentials {
		if r.Name == name {
			return &r, nil
		}
	}
	return nil, nil
}

// SignIn is an interactive SSO sign-in to the daemon.
type SignIn struct {
	Credential string
	StartURL   string
	Region     string
	// First is the role a new credential is stored with. It is left nil for one
	// the daemon has, which keeps its own.
	First *Role
	// Allowed is every role the credential may serve. Nil keeps the stored
	// list. Adding a role to a credential the daemon has needs the user's
	// approval: the call fails with CodeApprovalRequired, and works when
	// repeated after it.
	Allowed []Role
	// DeviceCode signs in with a device code instead of a local browser.
	DeviceCode bool
}

// Prompt is what the user must see to complete a sign-in: a URL, with the code
// to type there for a device-code sign-in.
type Prompt struct{ URL, Code string }

// SignIn signs in, calling show once with what the user needs. It returns once
// the user has signed in, and the daemon holds the session.
func (c *Client) SignIn(ctx context.Context, in SignIn, show func(Prompt)) error {
	provider := map[string]any{"type": SourceSSO, "start_url": in.StartURL, "sso_region": in.Region}
	params := map[string]any{"credential": in.Credential, "provider": provider}
	if in.First != nil {
		provider["account_id"], provider["role_name"] = in.First.AccountID, in.First.RoleName
		params["tags"] = map[string]string{"created-by": "aws-use"}
	}
	if in.Allowed != nil {
		provider["allowed_roles"] = in.Allowed
	}
	if in.DeviceCode {
		provider["remote"] = true
	}
	return c.call(ctx, "credential/bootstrap", params, nil, func(p progress) error {
		switch p.Type {
		case "authorize_url":
			return showHTTPS(show, Prompt{URL: p.URL})
		case "device_code":
			return showHTTPS(show, Prompt{URL: p.VerificationURI, Code: p.UserCode})
		case "select_account", "select_role", "enter_account_id", "enter_role_name":
			return errors.New("credsd asked which role to sign in with, which aws-use can't answer")
		}
		return nil
	})
}

func showHTTPS(show func(Prompt), p Prompt) error {
	if !strings.HasPrefix(p.URL, "https://") {
		return errors.New("credsd sent a sign-in URL that isn't https")
	}
	p.URL, p.Code = printable(p.URL), printable(p.Code)
	show(p)
	return nil
}

// Serves checks that the daemon hands out credentials for a role. The
// credentials themselves are dropped unread.
func (c *Client) Serves(ctx context.Context, name string, r Role) error {
	return c.call(ctx, "credential/get", map[string]any{
		"credential": name, "account_id": r.AccountID, "role_name": r.RoleName,
	}, nil, nil)
}

// SignOut is what a sign-out did.
type SignOut struct {
	// SignedOut is false when there was no session.
	SignedOut bool `json:"signed_out"`
	// Provider is what happened to the session on AWS.
	Provider string `json:"provider"`
	StartURL string `json:"start_url"`
}

// ProviderFailed is a SignOut.Provider: AWS may still hold the session.
const ProviderFailed = "failed"

// SignOut ends the credential's session, here and on AWS. The daemon keeps the
// credential's entry, and its roles.
func (c *Client) SignOut(ctx context.Context, name string) (SignOut, error) {
	var out SignOut
	err := c.call(ctx, "credential/logout", map[string]any{"credential": name}, &out, nil)
	return out, err
}

type progress struct {
	Type            string `json:"type"`
	URL             string `json:"url"`
	VerificationURI string `json:"verification_uri"`
	UserCode        string `json:"user_code"`
}

// message is any line the daemon sends: a progress notification, which has a
// Method, or the response.
type message struct {
	ID     *int            `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
		Data    struct {
			Code        string `json:"code"`
			Remediation any    `json:"remediation"`
		} `json:"data"`
	} `json:"error"`
}

// call makes one request and decodes its result into result, unless that is
// nil. onProgress gets each progress notification; its error ends the call,
// which closes the connection and so cancels a sign-in.
func (c *Client) call(ctx context.Context, method string, params map[string]any, result any, onProgress func(progress) error) error {
	timeout := callTimeout
	if onProgress != nil {
		timeout = signInTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.socket)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if params == nil {
		params = map[string]any{}
	}
	const id = 1
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return callError(ctx, method, err)
	}
	lines := bufio.NewReaderSize(conn, 4096)
	for {
		line, err := readLine(lines)
		if err != nil {
			return callError(ctx, method, err)
		}
		// A line's content never goes into an error: it can hold credentials.
		var m message
		if json.Unmarshal(line, &m) != nil {
			return fmt.Errorf("credsd: unreadable answer to %s", method)
		}
		switch {
		case m.Method == "notifications/progress" && onProgress != nil:
			var p progress
			if json.Unmarshal(m.Params, &p) != nil {
				return fmt.Errorf("credsd: unreadable progress of %s", method)
			}
			if err := onProgress(p); err != nil {
				return err
			}
		case m.Method != "":
		case m.Error != nil:
			remediation, _ := m.Error.Data.Remediation.(string)
			return &Error{Code: m.Error.Data.Code, Message: printable(m.Error.Message), Remediation: printable(remediation)}
		case m.ID != nil && *m.ID == id:
			if result == nil {
				return nil
			}
			if json.Unmarshal(m.Result, result) != nil {
				return fmt.Errorf("credsd: unreadable result of %s", method)
			}
			return nil
		}
	}
}

func callError(ctx context.Context, method string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("credsd: %s: %w", method, ctx.Err())
	}
	return fmt.Errorf("credsd: %s: %w", method, err)
}

// readLine reads one line of at most maxLine bytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		switch {
		case len(line) > maxLine:
			return nil, errors.New("answer too long")
		case err == nil:
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF):
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

// printable drops control characters, so the daemon's text can't drive the
// terminal it is shown on.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

const maxName = 64

var badNameChar = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// CredentialName is the name the AWS CLI gives the credential of an
// sso-session, so that both tools share one sign-in.
func CredentialName(session string) string {
	name := "sso." + session
	safe := badNameChar.ReplaceAllString(name, "-")
	if safe == name && len(name) <= maxName {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	const hash = 8
	return safe[:min(len(safe), maxName-hash-1)] + "-" + hex.EncodeToString(sum[:])[:hash]
}
