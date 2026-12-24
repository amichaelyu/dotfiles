package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A dotfiles server hands out bundles (tools, shell config, macOS settings) to machines that
// prove themselves with an SSH key, so they need no GitHub or Bitwarden sign-in. Each request
// is signed with `ssh-keygen -Y sign -n dotfiles` over these lines:
//
//	dotfiles-v1
//	METHOD
//	full URL
//	unix time
//	sha256 of the body (hex)

const signNamespace = "dotfiles"

// serverURL is the configured server: $DOTFILES_SERVER, else the one saved for this machine.
func serverURL() string {
	s := os.Getenv("DOTFILES_SERVER")
	if s == "" {
		s = ReadMachineConfig().Server
	}
	return strings.TrimRight(strings.TrimSpace(s), "/")
}

// checkServerURL insists on https (bundles are trusted because of it), except on localhost.
func checkServerURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q isn't a server URL (like https://example.com/dotfiles)", s)
	}
	if u.Scheme != "https" && u.Hostname() != "localhost" && !strings.HasSuffix(u.Hostname(), ".localhost") {
		return fmt.Errorf("%s: the server has to use https", s)
	}
	return nil
}

// server is a dotfiles server plus the SSH key used to talk to it.
type server struct {
	URL string
	Key string // private key file, or a public key file whose private half is in ssh-agent
}

type serverMe struct {
	Status      string   `json:"status"` // admin | approved | pending | unknown
	Name        string   `json:"name"`
	Scopes      []string `json:"scopes"`
	Code        string   `json:"code"`
	Fingerprint string   `json:"fingerprint"`
	ExpiresAt   string   `json:"expiresAt"`
}

func (m serverMe) allowed() bool { return m.Status == "admin" || m.Status == "approved" }

type bundleInfo struct {
	Scope    string `json:"scope"`
	Platform string `json:"platform"`
	Sha256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

func sha256Hex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// loadKeychainKey puts a Keychain-held key into ssh-agent when it isn't there (after a reboot the
// agent starts empty), so ssh-keygen doesn't ask for a passphrase nobody knows.
func loadKeychainKey(key string) {
	if !IsMac {
		return
	}
	pub, err := os.ReadFile(strings.TrimSuffix(key, ".pub") + ".pub")
	if f := strings.Fields(string(pub)); err == nil && len(f) > 1 && !strings.Contains(Out("ssh-add", "-L"), f[1]) {
		_ = Run("/usr/bin/ssh-add", "-q", "--apple-load-keychain")
	}
}

func (s server) sign(msg string) (string, error) {
	loadKeychainKey(s.Key)
	tmp, err := os.MkdirTemp("", "dotfiles-sign")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	f := filepath.Join(tmp, "msg")
	if err := os.WriteFile(f, []byte(msg), 0o600); err != nil {
		return "", err
	}
	cmd := exec.Command("ssh-keygen", "-Y", "sign", "-n", signNamespace, "-f", s.Key, f)
	cmd.Stdin = os.Stdin // a passphrase prompt goes to the terminal
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("signing with %s: %w\n%s", s.Key, err, strings.TrimSpace(string(out)))
	}
	b, err := os.ReadFile(f + ".sig")
	if err != nil {
		return "", err
	}
	var sig strings.Builder
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, "-----") {
			sig.WriteString(strings.TrimSpace(l))
		}
	}
	return sig.String(), nil
}

// do sends a signed request and returns the status, headers and body.
func (s server) do(method, path string, body []byte, headers map[string]string) (int, http.Header, []byte, error) {
	full := s.URL + path
	now := fmt.Sprint(time.Now().Unix())
	sig, err := s.sign(strings.Join([]string{"dotfiles-v1", method, full, now, sha256Hex(body)}, "\n"))
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequest(method, full, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("X-Dotfiles-Time", now)
	req.Header.Set("X-Dotfiles-Signature", sig)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		return fmt.Errorf("the server redirects to %s; use that address instead", r.URL)
	}}
	res, err := c.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, b, err
}

// call sends JSON (nil for none), expects a 2xx, and decodes the answer into out (nil to ignore).
func (s server) call(method, path string, in, out any) error {
	var body []byte
	h := map[string]string{}
	if in != nil {
		body, _ = json.Marshal(in)
		h["Content-Type"] = "application/json"
	}
	code, _, b, err := s.do(method, path, body, h)
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return serverError(code, b)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func serverError(code int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return errors.New("server: " + e.Error)
	}
	return fmt.Errorf("server answered HTTP %d", code)
}

// me asks what this key may do. "Not approved" is an answer, not an error.
func (s server) me() (serverMe, error) {
	code, _, b, err := s.do("GET", "/me", nil, nil)
	if err != nil {
		return serverMe{}, err
	}
	var m serverMe
	if json.Unmarshal(b, &m) != nil || m.Status == "" {
		return m, serverError(code, b)
	}
	return m, nil
}

func (s server) bundles() ([]bundleInfo, error) {
	var r struct {
		Bundles []bundleInfo `json:"bundles"`
	}
	return r.Bundles, s.call("GET", "/bundles", nil, &r)
}

// agentKeys writes the ed25519 public keys held by ssh-agent (a forwarded agent included) to dir
// and returns the files; ssh-keygen signs through the agent when given one of them.
func agentKeys(dir string) []string {
	var out []string
	for i, l := range strings.Split(Out("ssh-add", "-L"), "\n") {
		if strings.HasPrefix(l, "ssh-ed25519 ") {
			p := filepath.Join(dir, fmt.Sprintf("agent-%d.pub", i))
			if os.WriteFile(p, []byte(l+"\n"), 0o600) == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// connect finds a key the server already accepts: $DOTFILES_SSH_KEY, this device's key, then
// whatever ssh-agent holds. If none is accepted it returns the device's own key (possibly not
// created yet) with status "unknown" or "pending". Call cleanup when done with the server.
func connect(base string) (s server, me serverMe, cleanup func(), err error) {
	cleanup = func() {}
	if err = checkServerURL(base); err != nil {
		return
	}
	s = server{URL: base, Key: keyPath}
	me = serverMe{Status: "unknown"}
	if k := os.Getenv("DOTFILES_SSH_KEY"); k != "" {
		s.Key = ExpandHome(k)
		me, err = s.me()
		return
	}
	if Exists(keyPath) {
		if me, err = s.me(); err != nil || me.allowed() {
			return
		}
	}
	tmp, terr := os.MkdirTemp("", "dotfiles-agent")
	if terr != nil {
		return
	}
	cleanup = func() { os.RemoveAll(tmp) }
	for _, k := range agentKeys(tmp) {
		a := server{URL: base, Key: k}
		if m, aerr := a.me(); aerr == nil && m.allowed() {
			return a, m, cleanup, nil
		}
	}
	return
}

// connectAs connects and requires the given status ("admin" or "approved"; admins pass both).
func connectAs(status string) (server, func(), error) {
	base := serverURL()
	if base == "" {
		return server{}, nil, errors.New("no dotfiles server set; run `dotfiles publish --server URL` once, or set DOTFILES_SERVER")
	}
	s, me, cleanup, err := connect(base)
	if err != nil {
		cleanup()
		return s, nil, err
	}
	if !me.allowed() || (status == "admin" && me.Status != "admin") {
		cleanup()
		if status == "admin" {
			return s, nil, fmt.Errorf("this machine's SSH key isn't an admin on %s", base)
		}
		return s, nil, fmt.Errorf("this machine's SSH key isn't approved on %s (any more); run `dotfiles setup`", base)
	}
	return s, cleanup, nil
}

// ---------------------------------------------------------------------------- devices (admin)

type serverDevice struct {
	Name        string   `json:"name"`
	Fingerprint string   `json:"fingerprint"`
	PublicKey   string   `json:"publicKey"`
	Scopes      []string `json:"scopes"`
	OS          string   `json:"os"`
	LastSeen    string   `json:"lastSeen"`
	Code        string   `json:"code"` // pending only
}

type deviceList struct {
	Devices []serverDevice `json:"devices"`
	Pending []serverDevice `json:"pending"`
}

func plainCode(s string) string {
	return strings.NewReplacer("-", "", " ", "").Replace(strings.ToUpper(s))
}

// CmdApprove lets a waiting machine in: approve CODE [--name NAME] [--scopes a,b].
func CmdApprove(args []string) error {
	code, name, scopes := "", "", []string{defaultScope}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--name" && i+1 < len(args):
			i++
			name = args[i]
		case args[i] == "--scopes" && i+1 < len(args):
			i++
			scopes = strings.Split(args[i], ",")
		case code == "" && !strings.HasPrefix(args[i], "-"):
			code = args[i]
		default:
			return errors.New("usage: dotfiles approve CODE [--name NAME] [--scopes a,b]")
		}
	}
	if code == "" {
		return errors.New("usage: dotfiles approve CODE [--name NAME] [--scopes a,b]")
	}
	s, cleanup, err := connectAs("admin")
	if err != nil {
		return err
	}
	defer cleanup()
	var l deviceList
	if err := s.call("GET", "/devices", nil, &l); err != nil {
		return err
	}
	for _, p := range l.Pending {
		if plainCode(p.Code) != plainCode(code) {
			continue
		}
		if name == "" {
			name = p.Name
		}
		fmt.Printf("\n  machine  %s (%s)\n  key      %s\n  gets     %s\n\n", name, p.OS, p.Fingerprint, strings.Join(scopes, ", "))
		if !confirm("Does the key match the one shown on that machine?") {
			return errors.New("not approved")
		}
		if err := s.call("POST", "/approve", map[string]any{"code": p.Code, "name": name, "scopes": scopes}, nil); err != nil {
			return err
		}
		Say("approved %s", name)
		return nil
	}
	return errors.New("no machine is waiting with that code (codes last 15 minutes)")
}

// CmdDevices: list | add NAME KEY | add NAME... | add --all | revoke NAME.
func CmdDevices(args []string) error {
	s, cleanup, err := connectAs("admin")
	if err != nil {
		return err
	}
	defer cleanup()
	var l deviceList
	if err := s.call("GET", "/devices", nil, &l); err != nil {
		return err
	}
	switch {
	case len(args) == 0 || args[0] == "list":
		for _, d := range l.Devices {
			seen := "never used"
			if d.LastSeen != "" {
				seen = "last seen " + strings.SplitN(d.LastSeen, "T", 2)[0]
			}
			fmt.Printf("%-20s %-12s %s\n", d.Name, strings.Join(d.Scopes, ","), dim(seen+"  "+d.Fingerprint))
		}
		for _, p := range l.Pending {
			fmt.Printf("%-20s %s %s\n", p.Name, "waiting: dotfiles approve "+p.Code, dim(p.Fingerprint))
		}
		if len(l.Devices)+len(l.Pending) == 0 {
			fmt.Println("no devices yet")
		}
		return nil
	case args[0] == "add" && len(args) > 2 && (strings.HasPrefix(args[2], "ssh-") || strings.HasSuffix(args[2], ".pub")):
		key := strings.Join(args[2:], " ")
		if strings.HasSuffix(args[2], ".pub") {
			b, err := os.ReadFile(ExpandHome(args[2]))
			if err != nil {
				return err
			}
			key = strings.TrimSpace(string(b))
		}
		if err := s.call("POST", "/devices", map[string]any{"name": args[1], "publicKey": key, "scopes": []string{defaultScope}}, nil); err != nil {
			return err
		}
		Say("%s is allowed. On it, run:", args[1])
		fmt.Printf("\n    macOS, Linux:          curl -fsSL %s/install | sh\n    Windows (PowerShell):  irm %s/install | iex\n\n", s.URL, s.URL)
		return nil
	case args[0] == "add" && len(args) > 1: // keys the dotfiles repo already trusts
		d, err := LoadData()
		if err != nil {
			return err
		}
		want, found := set(args[1:]), 0
		for _, k := range d.SSHKeys {
			if args[1] != "--all" && !want[k.Name] {
				continue
			}
			found++
			if err := s.call("POST", "/devices", map[string]any{"name": k.Name, "publicKey": k.Key, "scopes": []string{defaultScope}}, nil); err != nil {
				Warn("%s: %v", k.Name, err)
				continue
			}
			Say("%s can read %s", k.Name, defaultScope)
		}
		if found == 0 {
			return fmt.Errorf("no such device in %s (see `dotfiles keys`)", sshKeysFile)
		}
		return nil
	case args[0] == "revoke" && len(args) == 2:
		if err := s.call("DELETE", "/devices/"+url.PathEscape(args[1]), nil, nil); err != nil {
			return err
		}
		Say("revoked %s", args[1])
		return nil
	}
	return errors.New("usage: dotfiles devices [add NAME \"ssh-ed25519 ...\"|KEY.pub] [add NAME...|--all] [revoke NAME]")
}

// revokeOnServer drops a device's key from the dotfiles server, if it's there.
func revokeOnServer(publicKey string) error {
	s, cleanup, err := connectAs("admin")
	if err != nil {
		return err
	}
	defer cleanup()
	var l deviceList
	if err := s.call("GET", "/devices", nil, &l); err != nil {
		return err
	}
	for _, d := range l.Devices {
		if d.PublicKey == publicKey {
			if err := s.call("DELETE", "/devices/"+url.PathEscape(d.Name), nil, nil); err != nil {
				return err
			}
			Say("revoked on %s", s.URL)
		}
	}
	return nil
}
