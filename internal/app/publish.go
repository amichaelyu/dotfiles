package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// defaultScope is the bundle `dotfiles publish` builds: enough to code on a machine that isn't
// signed in to anything.
const defaultScope = "coding"

var platforms = []string{"darwin", "linux", "windows"}

// publishSpec says what goes in the bundle. Paths are relative to the chezmoi source dir.
type publishSpec struct {
	Groups    []string // package groups
	Files     map[string][]string
	Externals []string // targets in .chezmoiexternal.toml, matched by prefix
}

var zshFiles = []string{"dot_zshrc", "dot_zshenv", "dot_zprofile", "dot_config/zsh"}

// codingSpec has no windows entry yet: there's no Windows config or package list to publish.
var codingSpec = publishSpec{
	Groups:    []string{"cli", "dev"},
	Files:     map[string][]string{"darwin": zshFiles, "linux": append([]string{"dot_bashrc"}, zshFiles...)},
	Externals: []string{".oh-my-zsh", ".config/zsh/"},
}

// Templates using these can't render (or shouldn't) on a machine that only has the bundle.
var privateRef = regexp.MustCompile(`\.config/dotfiles/secrets|\.identity\b|\.ssh_keys\b`)

// otherPlatform reports whether a file is named for another OS, like os/linux.zsh on darwin.
func otherPlatform(name, platform string) bool {
	base := strings.SplitN(name, ".", 2)[0]
	return base != platform && contains(platforms, base)
}

// stageBundle writes one platform's bundle, a small chezmoi source dir, to dir. It returns
// false if there's nothing to publish for that platform.
func stageBundle(d *Data, spec publishSpec, platform, dir string) (bool, error) {
	found := false
	for _, p := range spec.Files[platform] {
		root := filepath.Join(d.Src(), p)
		if !Exists(root) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			if !e.Type().IsRegular() || e.Name() == ".DS_Store" || strings.HasSuffix(e.Name(), ".swp") || otherPlatform(e.Name(), platform) {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.HasSuffix(path, ".tmpl") && privateRef.Match(b) {
				return nil
			}
			rel, err := filepath.Rel(d.Src(), path)
			if err != nil {
				return err
			}
			found = true
			return stageFile(dir, rel, b)
		})
		if err != nil {
			return false, err
		}
	}

	if ext := filepath.Join(d.Src(), ".chezmoiexternal.toml"); found && Exists(ext) {
		var all, keep = map[string]map[string]any{}, map[string]map[string]any{}
		if _, err := toml.DecodeFile(ext, &all); err != nil {
			return false, fmt.Errorf(".chezmoiexternal.toml: %w", err)
		}
		for target, v := range all {
			for _, p := range spec.Externals {
				if strings.HasPrefix(target, p) {
					keep[target] = v
				}
			}
		}
		if err := stageTOML(dir, ".chezmoiexternal.toml", keep); err != nil {
			return false, err
		}
	}

	groups := map[string]any{}
	taps := map[string]bool{}
	for _, name := range spec.Groups {
		g, ok := d.Packages.Groups[name]
		if !ok {
			continue
		}
		out := map[string]any{"description": g.Description}
		switch platform {
		case "darwin":
			out["brew"], out["cask"] = nonNil(g.Brew), nonNil(g.Cask)
			for _, p := range append(append([]string{}, g.Brew...), g.Cask...) {
				for _, t := range d.Packages.TrustedTaps.Taps {
					if strings.HasPrefix(p, t+"/") {
						taps[t] = true
					}
				}
			}
		case "linux":
			out["mise"] = nonNil(g.Mise)
		default:
			continue
		}
		groups[name] = out
	}
	if len(groups) > 0 {
		found = true
		pk := map[string]any{"groups": groups, "trusted_taps": map[string]any{"taps": keys(taps)}}
		if err := stageTOML(dir, packagesFile, map[string]any{"packages": pk}); err != nil {
			return false, err
		}
	}

	if platform == "darwin" && Exists(filepath.Join(d.Src(), macosFile)) {
		m, err := loadMacos(d.Src())
		if err != nil {
			return false, err
		}
		// Apple's own settings only. App settings and turned-off system shortcuts (Spotlight's,
		// for Raycast) belong with the apps, which this bundle doesn't install.
		prefs := map[string]map[string]any{}
		for dom, v := range m.Macos.Prefs {
			if _, name := splitDomain(dom); name == "NSGlobalDomain" || strings.HasPrefix(name, "com.apple.") {
				prefs[dom] = v
			}
		}
		if _, err := writeMacos(dir, prefs, nil); err != nil {
			return false, err
		}
	}
	return found, nil
}

func stageFile(dir, rel string, b []byte) error {
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

func stageTOML(dir, rel string, v any) error {
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(v); err != nil {
		return err
	}
	return stageFile(dir, rel, b.Bytes())
}

// packBundle makes a .tar.gz that's byte-identical for identical contents, so unchanged bundles
// aren't uploaded or downloaded again. It also returns the file list and all text, for review.
func packBundle(dir string) (gz []byte, files []string, text string, err error) {
	if err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	}); err != nil {
		return
	}
	sort.Strings(files)
	var buf bytes.Buffer
	var all strings.Builder
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, f := range files {
		b, rerr := os.ReadFile(filepath.Join(dir, f))
		if rerr != nil {
			return nil, nil, "", rerr
		}
		all.Write(b)
		all.WriteString("\n")
		if err = tw.WriteHeader(&tar.Header{Name: f, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return
		}
		if _, err = tw.Write(b); err != nil {
			return
		}
	}
	if err = tw.Close(); err != nil {
		return
	}
	if err = zw.Close(); err != nil {
		return
	}
	return buf.Bytes(), files, all.String(), nil
}

// CmdPublish builds the bundle for each platform and uploads the ones that changed:
// publish [--server URL] [--dry-run].
func CmdPublish(args []string) error {
	dry := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--dry-run":
			dry = true
		case args[i] == "--server" && i+1 < len(args):
			i++
			u := strings.TrimRight(args[i], "/")
			if err := checkServerURL(u); err != nil {
				return err
			}
			mc := ReadMachineConfig()
			if mc.SourceDir == "" {
				return errors.New("no dotfiles repo configured yet; run `dotfiles setup`")
			}
			mc.Server = u
			if err := WriteMachineConfig(mc); err != nil {
				return err
			}
		default:
			return errors.New("usage: dotfiles publish [--server URL] [--dry-run]")
		}
	}
	d, err := LoadData()
	if err != nil {
		return err
	}

	type built struct {
		platform string
		gz       []byte
	}
	var out []built
	for _, p := range platforms {
		dir, err := os.MkdirTemp("", "dotfiles-publish")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		ok, err := stageBundle(d, codingSpec, p, dir)
		if err != nil {
			return err
		}
		if !ok {
			Say("%s: nothing to publish yet", p)
			continue
		}
		gz, files, text, err := packBundle(dir)
		if err != nil {
			return err
		}
		if hits := secretHits(d, text); len(hits) > 0 {
			return fmt.Errorf("%s bundle not published, possible secrets: %s", p, strings.Join(hits, ", "))
		}
		if dry {
			Say("%s: %d files, %d bytes", p, len(files), len(gz))
			for _, f := range files {
				fmt.Println("    " + f)
			}
		}
		out = append(out, built{p, gz})
	}
	if dry {
		return nil
	}

	s, cleanup, err := connectAs("admin")
	if err != nil {
		return err
	}
	defer cleanup()
	have, err := s.bundles()
	if err != nil {
		return err
	}
	current := map[string]string{}
	for _, b := range have {
		current[b.Scope+"/"+b.Platform] = b.Sha256
	}
	for _, b := range out {
		path := defaultScope + "/" + b.platform
		if current[path] == sha256Hex(b.gz) {
			Say("%s: unchanged", path)
			continue
		}
		code, _, body, err := s.do("PUT", "/bundles/"+path, b.gz, map[string]string{"Content-Type": "application/gzip"})
		if err != nil {
			return err
		}
		if code/100 != 2 {
			return serverError(code, body)
		}
		Say("%s: published", path)
	}
	return nil
}
