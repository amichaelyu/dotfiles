# Sets up the coding environment on Windows, inside WSL (Ubuntu): installs WSL if it's missing,
# then runs the normal Linux installer in it. Works in Windows PowerShell 5.1 and PowerShell 7.
#
#   irm https://YOUR-SERVER/install | iex
#
# Options (env): DOTFILES_SERVER (the dotfiles server; its /install sets this), DOTFILES_DISTRO=Ubuntu
# Safe to run again: each step is skipped when it's already done.

function Install-DotfilesWsl {
    $ErrorActionPreference = 'Stop'
    $env:WSL_UTF8 = '1' # wsl.exe prints UTF-16 otherwise
    $server = $env:DOTFILES_SERVER
    if (-not $server) { throw 'DOTFILES_SERVER is not set; run the install command from your dotfiles server' }
    if ($server -notmatch '^https?://[A-Za-z0-9.:/_-]+$') { throw "DOTFILES_SERVER is not a plain URL: $server" }
    $distro = if ($env:DOTFILES_DISTRO) { $env:DOTFILES_DISTRO } else { 'Ubuntu' }

    function Say($text) { Write-Host '==> ' -ForegroundColor Blue -NoNewline; Write-Host $text }

    # Native commands report failure through $LASTEXITCODE. Stderr is left alone: Windows
    # PowerShell turns redirected stderr into errors.
    function Test-Wsl {
        if (-not (Get-Command wsl.exe -ErrorAction SilentlyContinue)) { return $false }
        cmd.exe /c 'wsl.exe --status >nul 2>&1'
        return $LASTEXITCODE -eq 0
    }
    function Get-Distro {
        $names = cmd.exe /c 'wsl.exe --list --quiet 2>nul'
        if ($LASTEXITCODE -ne 0) { return @() }
        return @($names | ForEach-Object { $_.Trim() } | Where-Object { $_ })
    }
    # Runs a script in the distro. It travels as base64 so no quoting is lost on the way, and from
    # a file so the script can still read the keyboard.
    function Invoke-Distro($user, $script) {
        $b64 = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(($script -replace "`r", '')))
        $run = "f=`$(mktemp); echo $b64 | base64 -d > `$f; sh `$f; c=`$?; rm -f `$f; exit `$c"
        wsl.exe -d $distro -u $user --cd / --exec sh -c $run
        if ($LASTEXITCODE -ne 0) { throw "a setup step in $distro failed (exit $LASTEXITCODE)" }
    }

    if (-not (Test-Wsl)) {
        Say 'installing WSL (Windows asks for administrator permission)'
        $p = Start-Process wsl.exe -ArgumentList '--install', '--no-distribution' -Verb RunAs -Wait -PassThru
        if ($p.ExitCode -notin 0, 3010) {
            throw "installing WSL failed (exit $($p.ExitCode)). It needs virtualization turned on, and a work PC may block it"
        }
        if ($p.ExitCode -eq 3010 -or -not (Test-Wsl)) {
            Say 'WSL is installed. Restart Windows, then run the same command again to finish.'
            return
        }
    }

    if ((Get-Distro) -notcontains $distro) {
        Say "installing $distro"
        wsl.exe --install -d $distro --no-launch
        if ($LASTEXITCODE -ne 0 -or (Get-Distro) -notcontains $distro) {
            throw "installing $distro failed. If Windows asked for a restart, restart and run this again"
        }
    }

    # The Linux user: the distro's existing one, or a new one named after the Windows user.
    $name = ($env:USERNAME.ToLower() -replace '[^a-z0-9_-]', '') -replace '^[^a-z_]+', ''
    if (-not $name) { $name = 'dev' }
    Say "preparing $distro"
    Invoke-Distro 'root' @"
set -e
umask 022 # WSL can start commands with 000
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq zsh git curl unzip build-essential openssh-client ca-certificates sudo > /dev/null
user=`$(getent passwd 1000 | cut -d: -f1)
if [ -z "`$user" ]; then
  user=$name
  useradd -m -u 1000 -G sudo -s /usr/bin/zsh "`$user"
  echo "Choose a password for the Linux user `$user (sudo asks for it):"
  until passwd "`$user"; do echo 'try again'; done
  touch /etc/wsl.conf
  grep -q '^\[user\]' /etc/wsl.conf || printf '\n[user]\ndefault=%s\n' "`$user" >> /etc/wsl.conf
fi
usermod -s /usr/bin/zsh "`$user"
"@
    $user = (wsl.exe -d $distro -u root --cd / --exec id -un 1000 | Out-String).Trim()
    if (-not $user) { throw "couldn't find the Linux user in $distro" }

    # The key you allowed on the server may be this Windows account's: use the same one in WSL.
    $key = Join-Path (Join-Path $env:USERPROFILE '.ssh') 'id_ed25519'
    if ((Test-Path $key) -and (Test-Path "$key.pub")) {
        $priv = [Convert]::ToBase64String([IO.File]::ReadAllBytes($key))
        $pub = [Convert]::ToBase64String([IO.File]::ReadAllBytes("$key.pub"))
        # Piped in, not passed as an argument, so the private key never shows in a process list.
        "$priv $pub" | wsl.exe -d $distro -u $user --cd '~' --exec sh -c 'umask 077; read -r a b; mkdir -p .ssh; if [ -e .ssh/id_ed25519 ]; then echo keep; else echo $a | base64 -di > .ssh/id_ed25519; echo $b | tr -d [:space:] | base64 -d > .ssh/id_ed25519.pub; fi' | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'copying the SSH key into WSL failed' }
        Say "WSL uses this Windows account's SSH key (unless it already had one)"
    }

    wsl.exe -d $distro -u $user --cd '~' --exec sh -c "umask 022; s=`$(curl -fsSL $server/install) && exec sh -c `"`$s`""
    if ($LASTEXITCODE -ne 0) { throw "setup in $distro failed (exit $LASTEXITCODE); run the same command again to retry" }

    # Restart the distro so the default user applies.
    wsl.exe --terminate $distro | Out-Null
    Say "done. Open $distro from the Start menu or Windows Terminal, or run: wsl -d $distro"
}

Install-DotfilesWsl
