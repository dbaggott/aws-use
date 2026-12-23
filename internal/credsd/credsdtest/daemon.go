// Package credsdtest is a fake credential daemon for tests, on a real socket.
package credsdtest

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dbaggott/aws-use/internal/credsd"
)

// Daemon is a fake daemon in front of one Identity Center user. Set its fields
// before the calls they are for.
type Daemon struct {
	mu sync.Mutex
	// Protocol is what system/health answers.
	Protocol int
	// Assigned is the roles the user has, by account ID.
	Assigned map[string][]string
	// Credentials is what the daemon holds, by name.
	Credentials map[string]*Credential
	// Approved lets the next gated change through.
	Approved bool
	// SignInError, when set, is the code a sign-in fails with after its prompt.
	SignInError string
	// ListErrors is how many listings fail as AWS throttling does.
	ListErrors int
	// GetError, when set, is the code credential/get fails with.
	GetError string
	// LogoutProvider is the provider a sign-out reports.
	LogoutProvider string
	// Calls is the methods called, without system/health.
	Calls []string
	// Remote is the remote field of each sign-in.
	Remote []bool

	listener net.Listener
}

// Credential is one SSO credential the daemon holds.
type Credential struct {
	SignedIn bool
	Serves   []credsd.Role
}

// Start runs a fake daemon where aws-use will look for one, until the test
// ends or Stop.
func Start(t *testing.T) *Daemon {
	t.Helper()
	// Not t.TempDir, whose path can be too long for a socket.
	dir, err := os.MkdirTemp("", "credsd")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "s")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CREDENTIAL_DAEMON_SOCKET", socket)
	d := &Daemon{Protocol: 1, Assigned: map[string][]string{}, Credentials: map[string]*Credential{}, LogoutProvider: "ended", listener: l}
	t.Cleanup(func() { d.Stop(); _ = os.RemoveAll(dir) })
	go d.serve()
	return d
}

// Stop makes the daemon unavailable.
func (d *Daemon) Stop() { _ = d.listener.Close() }

// Called reports whether a method was called.
func (d *Daemon) Called(method string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Contains(d.Calls, method)
}

func (d *Daemon) serve() {
	for {
		conn, err := d.listener.Accept()
		if err != nil {
			return
		}
		go d.answer(conn)
	}
}

type params struct {
	Credential string `json:"credential"`
	AccountID  string `json:"account_id"`
	RoleName   string `json:"role_name"`
	Provider   struct {
		AccountID string        `json:"account_id"`
		RoleName  string        `json:"role_name"`
		Allowed   []credsd.Role `json:"allowed_roles"`
		Remote    bool          `json:"remote"`
	} `json:"provider"`
}

func (d *Daemon) answer(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
		Params params `json:"params"`
	}
	_ = json.Unmarshal(line, &req)
	send := func(v map[string]any) {
		v["jsonrpc"] = "2.0"
		b, _ := json.Marshal(v)
		_, _ = conn.Write(append(b, '\n'))
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if req.Method != "system/health" {
		d.Calls = append(d.Calls, req.Method)
	}
	result, code := d.do(req.Method, req.Params, func(step map[string]any) {
		send(map[string]any{"method": "notifications/progress", "params": step})
	})
	if code != "" {
		send(map[string]any{"id": req.ID, "error": map[string]any{
			"code": -32000, "message": "fake " + strings.ToLower(code),
			"data": map[string]any{"code": code, "remediation": "fix " + code},
		}})
		return
	}
	send(map[string]any{"id": req.ID, "result": result})
}

func (d *Daemon) do(method string, p params, progress func(map[string]any)) (result any, code string) {
	if method == "system/health" {
		return map[string]any{"protocol": d.Protocol}, ""
	}
	if method == "credential/list" {
		rows := []map[string]any{}
		for name, c := range d.Credentials {
			status := "no_session"
			if c.SignedIn {
				status = "active"
			}
			rows = append(rows, map[string]any{"credential": name, "source": credsd.SourceSSO, "status": status})
		}
		return map[string]any{"credentials": rows}, ""
	}
	c := d.Credentials[p.Credential]
	if method == "credential/bootstrap" {
		return map[string]any{}, d.bootstrap(c, p, progress)
	}
	if c == nil {
		return nil, credsd.CodeNotFound
	}
	if method == "credential/logout" {
		was := c.SignedIn
		c.SignedIn = false
		if !was {
			return map[string]any{"signed_out": false, "provider": "none"}, ""
		}
		return map[string]any{"signed_out": true, "provider": d.LogoutProvider}, ""
	}
	if method == "credential/get" && !slices.Contains(c.Serves, credsd.Role{AccountID: p.AccountID, RoleName: p.RoleName}) {
		return nil, credsd.CodeRoleNotAllowed
	}
	if !c.SignedIn {
		return nil, credsd.CodeReauthRequired
	}
	if method != "credential/get" && d.ListErrors > 0 {
		d.ListErrors--
		return nil, credsd.CodeUnavailable
	}
	switch method {
	case "credential/accounts":
		accounts := []map[string]any{}
		for id := range d.Assigned {
			accounts = append(accounts, map[string]any{"id": id, "name": "account-" + id[:1]})
		}
		return map[string]any{"accounts": accounts}, ""
	case "credential/roles":
		if len(d.Assigned[p.AccountID]) == 0 {
			return nil, credsd.CodeProviderRefused
		}
		roles := []map[string]any{}
		for _, r := range d.Assigned[p.AccountID] {
			roles = append(roles, map[string]any{"name": r, "servable": slices.Contains(c.Serves, credsd.Role{AccountID: p.AccountID, RoleName: r})})
		}
		return map[string]any{"roles": roles}, ""
	case "credential/get":
		if d.GetError != "" {
			return nil, d.GetError
		}
		return map[string]any{"material": map[string]any{"secret_access_key": "secret"}}, ""
	}
	return nil, "UNKNOWN"
}

func (d *Daemon) bootstrap(c *Credential, p params, progress func(map[string]any)) (code string) {
	asked := p.Provider.Allowed
	if p.Provider.AccountID != "" {
		asked = append(slices.Clone(asked), credsd.Role{AccountID: p.Provider.AccountID, RoleName: p.Provider.RoleName})
	}
	if c != nil {
		for _, r := range asked {
			if !slices.Contains(c.Serves, r) && !d.Approved {
				return credsd.CodeApprovalRequired
			}
		}
	}
	d.Remote = append(d.Remote, p.Provider.Remote)
	if p.Provider.Remote {
		progress(map[string]any{"type": "device_code", "verification_uri": "https://device.example/", "user_code": "ABCD-EFGH"})
	} else {
		progress(map[string]any{"type": "authorize_url", "url": "https://oidc.example/authorize"})
	}
	if d.SignInError != "" {
		return d.SignInError
	}
	if c == nil {
		c = &Credential{}
		d.Credentials[p.Credential] = c
	}
	if len(asked) > 0 {
		c.Serves = asked
	}
	c.SignedIn, d.Approved = true, false
	return ""
}
