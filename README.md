# dotfiles

One command to set up a Mac or Linux machine from your own dotfiles repo, then keep every
machine in sync on its own. Built on [chezmoi](https://chezmoi.io).

```sh
curl -fsSL https://raw.githubusercontent.com/amichaelyu/dotfiles/main/install.sh | sh
```

The installer drops a single `dotfiles` binary into `~/.local/bin` and starts the setup wizard. It first
asks what you're setting up: a **full setup** (below), or **Rex + Tailscale only**, which just makes the
machine reachable from [Rex](https://www.superlogical.com/rex): it installs Rex, puts its server on your
tailnet as `NAME-rex` (tag `tag:rex`, using the Tailscale built into Rex) and keeps it running (systemd
user service on Linux, the Rex app at login on macOS). Also `dotfiles rex-setup`. Windows isn't
supported yet: Rex has no released Windows server.

There's also **Coding only**: tools, zsh and macOS settings from your own server, unlocked by an SSH key,
with no GitHub or Bitwarden sign-in. See [Coding setup from a server](#coding-setup-from-a-server).

Full setup:

1. **Tools**: Xcode CLT + Homebrew on macOS, mise on Linux, plus the Bitwarden CLI (bw), git, gh, chezmoi, jj.
   Linux also gets zsh, git, curl, unzip, a C/C++ compiler and ssh from apt, dnf or pacman if any are missing
   (asks for sudo; without it, the rest still installs).
2. **Bitwarden, once**: sign in with your personal API key (the web vault opens to Settings → Security →
   Keys) and master password; your secrets and Zen backup download together. A saved `gh-token` then
   signs in to GitHub without the browser. The unlocked session is remembered for 12 hours (`bw lock` ends it).
3. **Your repo**: clone your existing dotfiles repo (default `<your GitHub username>/dotfiles-private`),
   or start a private one with that name from the built-in starter template.
4. **What this machine gets**: *terminal* (CLI tools only), *everything*, or *custom* groups, with
   optional per-app fine-tuning.
5. **Features**: daily auto-sync, a fresh SSH key for this device.

Change your mind later with `dotfiles config`.

## What it does for you

| | |
|---|---|
| **Packages** | Groups in `packages.toml` (cli, dev, desktop, …) install via Homebrew/App Store on macOS and mise on Linux. |
| **New apps** | Daily sync notices installs and files them in `inbox.toml`. Uninstalling an app only affects that machine (it's excluded there); `dotfiles remove PKG --everywhere` drops it from every machine. Drag-installed apps are adopted as Homebrew casks when one matches. |
| **Settings** | Curated `defaults` keys in `macos.toml` are applied and kept current. Every other setting you change is diffed daily and queued for review (`dotfiles prefs`). |
| **SSH keys** | Each device gets its own key, registered with GitHub for login and commit signing. `authorized_keys` and `allowed_signers` are generated on every machine; `dotfiles keys revoke` removes a lost device everywhere. |
| **Accounts** | `dotfiles login` signs in everything that isn't yet: CLI tools from Bitwarden secrets or their own login; browser-based apps (Slack, Figma, Zed, Raycast, Zoom) by opening each app or its sign-in page for you to finish, then noticing when you're in; QR codes for Discord/Steam; and a short checklist for the rest. |
| **Secrets** | Kept as attachments on one Bitwarden note, cached locally (0600), rendered into config files by chezmoi. Never in git. |
| **Sync** | Daily: capture → commit (jj) → fetch/rebase → leak guard (gitleaks + exact match on your secrets) → push → apply. |

## Commands

```
dotfiles setup | config                  first run / change this machine's choices
dotfiles status                          what's drifted or waiting for review
dotfiles sync | capture                  full daily sync / just pull live changes into the repo
dotfiles prefs [accept N | ignore N | watch]
dotfiles login [--status | --add ID | --skip ID]
dotfiles exclude [--rm] NAME            don't manage a package/app on this machine
dotfiles keys [revoke NAME | push HOST]
dotfiles secrets pull | push
dotfiles add [--secret] PATH             start tracking a file (--secret: via Bitwarden, never git)
dotfiles remove PKG [--everywhere]       uninstall here (or on every machine)
dotfiles publish | devices   coding setup for other machines, from your server
dotfiles zen-push HOST                   copy your whole Zen browser profile to another machine
dotfiles zen-backup | zen-restore        Zen profile (tabs, logins, extensions; no caches) <-> Bitwarden
```

## Coding setup from a server

For machines that shouldn't be signed in to your accounts, like a work laptop. They pull a small bundle from
a server you run, and prove who they are with their SSH key. Allow the new machine's public key from your main
machine, then run one command on the new one:

```sh
dotfiles devices add work-laptop "ssh-ed25519 AAAA..."     # main machine (or a .pub file)
curl -fsSL https://YOUR-SERVER/install | sh                # macOS, Linux
irm https://YOUR-SERVER/install | iex                      # Windows, in PowerShell
```

The key is `~/.ssh/id_ed25519`, or one in a forwarded ssh-agent. If it isn't allowed yet (or doesn't exist),
setup shows the exact `devices add` command to run on your main machine, and carries on once you have.

On Windows this sets up WSL: it installs WSL and Ubuntu if needed (a first WSL install needs a restart, then the
same command again), copies your Windows SSH key in, and runs the Linux setup there. PowerShell itself isn't configured.

The basics always install; you pick any of the rest:

| | macOS | Linux, WSL |
|---|---|---|
| **Basics**: zsh, git, curl, unzip, compiler, ssh | built in, plus Xcode CLT | apt, dnf or pacman |
| **Tools** (`cli` and `dev` groups) | Homebrew | mise |
| **Shell** (zsh config, theme, plugins) | ✓ | ✓ |
| **System settings** (Apple's own, from `macos.toml`) | ✓ | |

Files it replaces are saved in `~/.local/state/dotfiles/backup`. Afterwards `dotfiles sync` pulls changes and
`dotfiles config` changes what you picked. The machine never captures, commits or pushes, and gets no git
identity, secrets, SSH config or apps.

On your main machine, `dotfiles publish --server https://YOUR-SERVER` uploads the bundles (after the
same secret scan as a push) and remembers the server, so every `dotfiles sync` republishes. `--dry-run` lists
what would go in. `dotfiles devices` shows who can pull; `dotfiles devices add --all` lets in every key in
`ssh_keys.toml`.

### Running the server

`server/` is a small Cloudflare Worker with one R2 bucket. Its address, opened in a browser, shows the install
commands. Requests are signed with `ssh-keygen -Y sign`; routes are listed in `server/src/index.ts`.

Set your account, domain and bucket name in `server/wrangler.toml`, then:

```sh
cd server && bun install
bunx wrangler r2 bucket create NAME
bun run deploy
bunx wrangler secret put DOTFILES_ADMIN_KEYS     # paste ~/.ssh/id_ed25519.pub
```

The keys in that secret may publish and allow devices. Until it's set, the server lets nobody in.

**Changing the admin keys.** Setting the secret replaces the whole list, so include every key you want to keep. It
takes effect right away, with no deploy:

```sh
cd server
cat ~/.ssh/id_ed25519.pub other-admin.pub | bunx wrangler secret put DOTFILES_ADMIN_KEYS
bunx wrangler secret list                        # names only; values can't be read back
```

Other machines' keys aren't in the secret: use `dotfiles devices add` and `dotfiles devices revoke`.

## Your repo

Your dotfiles stay in **your own private repo**, `<your GitHub username>/dotfiles-private` by default
(the wizard fills in the username from your `gh` login). This repo only holds the tool and the starter
template (`template/`). Layout of a dotfiles repo:

```
home/                         chezmoi source (.chezmoiroot)
  .chezmoidata/               packages.toml, inbox.toml, macos.toml, ssh_keys.toml, identity.toml
  .chezmoiscripts/            one-line hooks: `dotfiles hook packages|prefs|zen|keys|agents`
  .zen/                       (optional) Zen browser user.js, chrome/, themes
  dot_zshrc, dot_config/…     your configs, as usual for chezmoi
```

Per-machine choices (profile, groups, excluded apps, auto-sync) live in `~/.config/chezmoi/chezmoi.toml`,
not in the repo.

## Development

```sh
go build ./cmd/dotfiles && ./dotfiles help
```

Releases: push a `v*` tag; GitHub Actions runs goreleaser and publishes macOS/Linux × arm64/amd64 binaries.
