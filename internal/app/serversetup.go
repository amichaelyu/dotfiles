package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
)

// modeServer marks a machine that pulls a bundle from a dotfiles server instead of having its own
// clone of the dotfiles repo. It never captures, commits or pushes.
const modeServer = "server"

var (
	bundleDir     = filepath.Join(Home, ".local/share/dotfiles/bundle")
	bundleShaFile = filepath.Join(StateDir, "bundle-sha256")
)

// CmdServerSetup sets this machine up from a dotfiles server: prove the SSH key (or wait
// until it's allowed), then install the tools, shell config and macOS settings the server has for this OS.
func CmdServerSetup() error {
	fmt.Println(titleStyle.Render("Coding setup"))
	mc := ReadMachineConfig()
	if mc.SourceDir != "" && mc.Mode != modeServer &&
		!confirm("This machine already uses the dotfiles repo at "+mc.SourceDir+". Switch it to the server's coding setup?") {
		return errors.New("cancelled")
	}
	base := serverURL()
	if base == "" {
		if err := huh.NewInput().Title("Dotfiles server").Placeholder("https://example.com/dotfiles").Value(&base).Run(); err != nil {
			return err
		}
		base = strings.TrimRight(strings.TrimSpace(base), "/")
	}
	ensureLocalBinOnPath()
	ensureLinuxBase() // before connecting: signing in needs ssh-keygen

	s, me, cleanup, err := connect(base)
	defer func() { cleanup() }()
	if err != nil {
		return err
	}
	if !me.allowed() {
		if me, err = waitAllowed(s); err != nil {
			return err
		}
	}
	Say("signed in to %s as %s", base, me.Name)

	all, err := s.bundles()
	if err != nil {
		return err
	}
	var scopes []string
	for _, b := range all {
		if b.Platform == runtime.GOOS {
			scopes = append(scopes, b.Scope)
		}
	}
	if len(scopes) == 0 {
		return fmt.Errorf("the server has nothing for %s yet; run `dotfiles publish` on your main machine", runtime.GOOS)
	}
	scope := scopes[0]
	if len(scopes) > 1 {
		if err := huh.NewSelect[string]().Title("Which setup?").Options(huh.NewOptions(scopes...)...).Value(&scope).Run(); err != nil {
			return err
		}
	}
	if mc.Mode != modeServer { // choices made for a repo setup don't carry over
		mc = MachineConfig{}
	}
	mc.Mode, mc.Server, mc.Scope, mc.SourceDir, mc.Profile = modeServer, base, scope, bundleDir, "full"
	if err := chooseParts(&mc); err != nil {
		return err
	}
	if err := ensureServerPrereqs(); err != nil {
		return err
	}
	_ = os.Remove(bundleShaFile) // always apply on setup
	if err := pullBundle(s, mc); err != nil {
		return err
	}
	fmt.Println()
	Say("done. `dotfiles sync` gets later changes; settings just for this machine go in ~/.zshrc.local")
	return nil
}

// waitAllowed shows this device's public key and waits until it's added on the main machine. The
// server takes no requests from unknown keys, so this only polls.
func waitAllowed(s server) (serverMe, error) {
	if !Exists(s.Key) {
		if s.Key != keyPath {
			return serverMe{}, fmt.Errorf("no SSH key at %s", s.Key)
		}
		if err := generateKey(); err != nil {
			return serverMe{}, err
		}
	}
	pub, err := os.ReadFile(strings.TrimSuffix(s.Key, ".pub") + ".pub")
	f := strings.Fields(string(pub))
	if err != nil || len(f) < 2 || f[0] != "ssh-ed25519" {
		return serverMe{}, fmt.Errorf("%s isn't an ed25519 key with its .pub next to it", s.Key)
	}
	name := sanitizeHostname(Hostname())
	fmt.Println()
	Say("this machine's SSH key isn't allowed yet. On your main machine, run:")
	fmt.Printf("\n    %s\n\n", lipgloss.NewStyle().Bold(true).Render(fmt.Sprintf("dotfiles devices add %s \"%s %s\"", name[:min(len(name), 64)], f[0], f[1])))
	Say("waiting (this continues by itself; ctrl-c to stop)...")
	for deadline := time.Now().Add(30 * time.Minute); time.Now().Before(deadline); {
		time.Sleep(5 * time.Second)
		if me, err := s.me(); err == nil && me.allowed() { // a network blip just means another try
			return me, nil
		}
	}
	return serverMe{}, errors.New("the key wasn't added within 30 minutes; run `dotfiles setup` again once it is")
}

func chooseParts(mc *MachineConfig) error {
	opts := []huh.Option[string]{
		huh.NewOption("Tools: CLI tools and toolchains", "tools"),
		huh.NewOption("Shell: zsh config, theme and plugins", "shell"),
	}
	if IsMac {
		opts = append(opts, huh.NewOption("macOS settings: Dock, Finder, keyboard, trackpad", "macos"))
	}
	for i := range opts {
		opts[i] = opts[i].Selected(len(mc.Parts) == 0 || contains(mc.Parts, opts[i].Value))
	}
	var picked []string
	if err := huh.NewMultiSelect[string]().Title("What should this machine get?").Options(opts...).
		Validate(func(v []string) error {
			if len(v) == 0 {
				return errors.New("pick at least one")
			}
			return nil
		}).Value(&picked).Run(); err != nil {
		return err
	}
	mc.Parts = picked
	return nil
}

// ensureServerPrereqs installs only what applying a bundle needs: chezmoi, and Homebrew on macOS.
// (On Linux the system packages are already in, and mise comes with the tools.)
func ensureServerPrereqs() error {
	if IsMac {
		ensureXcodeCLT()
		if err := ensureBrew(); err != nil {
			return err
		}
		if !Has("chezmoi") {
			Say("installing chezmoi")
			return Cmd{Args: []string{"brew", "install", "chezmoi"}}.Stream()
		}
		return nil
	}
	return ensureChezmoiLinux()
}

// pullBundle downloads the machine's bundle and applies it, unless it's the one already applied.
func pullBundle(s server, mc MachineConfig) error {
	h := map[string]string{}
	if b, err := os.ReadFile(bundleShaFile); err == nil {
		h["If-None-Match"] = `"` + strings.TrimSpace(string(b)) + `"`
	}
	code, _, body, err := s.do("GET", "/bundles/"+mc.Scope+"/"+runtime.GOOS, nil, h)
	if err != nil {
		return err
	}
	if code == 304 {
		Say("already up to date")
		return nil
	}
	if code != 200 {
		return serverError(code, body)
	}
	next := bundleDir + ".new"
	_ = os.RemoveAll(next)
	if err := unpackBundle(body, next); err != nil {
		return fmt.Errorf("unpacking the bundle: %w", err)
	}
	if err := os.RemoveAll(bundleDir); err != nil {
		return err
	}
	if err := os.Rename(next, bundleDir); err != nil {
		return err
	}
	if err := WriteMachineConfig(mc); err != nil {
		return err
	}
	if err := applyBundle(mc); err != nil {
		return err
	}
	// Written last, so a failed apply is retried on the next sync.
	if err := os.MkdirAll(StateDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(bundleShaFile, []byte(sha256Hex(body)+"\n"), 0o644)
}

func unpackBundle(gz []byte, dir string) error {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(h.Name) {
			return fmt.Errorf("unexpected entry %q", h.Name)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		if err := stageFile(dir, h.Name, b); err != nil {
			return err
		}
	}
}

func applyBundle(mc MachineConfig) error {
	d, err := LoadData()
	if err != nil {
		return err
	}
	if contains(mc.Parts, "tools") {
		if err := HookPackages(d); err != nil {
			return err
		}
	}
	if contains(mc.Parts, "shell") {
		if err := backupChanged(); err != nil {
			return err
		}
		Say("applying the shell config")
		if err := (Cmd{Args: []string{"chezmoi", "apply", "--force"}}).Stream(); err != nil {
			return err
		}
		if !Has("zsh") {
			Warn("zsh isn't installed here; install it with your package manager to use this config")
		} else if !strings.HasSuffix(os.Getenv("SHELL"), "/zsh") {
			Say("to make zsh your login shell: chsh -s \"$(command -v zsh)\"")
		}
	}
	if contains(mc.Parts, "macos") {
		return HookPrefs(d)
	}
	return nil
}

// backupChanged copies files the apply is about to replace: these machines don't capture edits, so
// an existing .zshrc (or a local change to it) would otherwise be lost.
func backupChanged() error {
	list, err := Cmd{Args: []string{"chezmoi", "managed", "--include", "files", "--path-style", "absolute"}}.Output()
	if err != nil {
		return err
	}
	dst, n := filepath.Join(StateDir, "backup", time.Now().Format("2006-01-02-150405")), 0
	for _, p := range strings.Split(list, "\n") {
		old, err := os.ReadFile(p)
		if err != nil {
			continue // not there yet
		}
		if now, err := (Cmd{Args: []string{"chezmoi", "cat", p}}).Output(); err == nil && now == strings.TrimSpace(string(old)) {
			continue
		}
		rel, err := filepath.Rel(Home, p)
		if err != nil {
			return err
		}
		if err := stageFile(dst, rel, old); err != nil {
			return err
		}
		n++
	}
	if n > 0 {
		Say("saved the %d files this replaces in %s", n, dst)
	}
	return nil
}

// serverSync is `dotfiles sync` on a server machine: get the current bundle and apply it.
func serverSync() error {
	ensureLocalBinOnPath() // where setup puts chezmoi on Linux
	s, cleanup, err := connectAs("approved")
	if err != nil {
		return err
	}
	defer cleanup()
	return pullBundle(s, ReadMachineConfig())
}

// serverConfig is `dotfiles config` on a server machine.
func serverConfig() error {
	ensureLocalBinOnPath() // where setup puts chezmoi on Linux
	mc := ReadMachineConfig()
	if err := chooseParts(&mc); err != nil {
		return err
	}
	if err := WriteMachineConfig(mc); err != nil {
		return err
	}
	return applyBundle(mc)
}

func serverStatus() error {
	mc := ReadMachineConfig()
	sha, _ := os.ReadFile(bundleShaFile)
	fmt.Printf("server:   %s\nsetup:    %s (%s)   parts: %s\nversion:  %.12s\n", mc.Server, mc.Scope, runtime.GOOS, strings.Join(mc.Parts, ", "), sha)
	return nil
}
