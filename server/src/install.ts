// One install address for every OS:
//   macOS, Linux:         curl -fsSL https://dotfiles.example.com/install | sh
//   Windows (PowerShell): irm https://dotfiles.example.com/install | iex
// PowerShell is recognised by its User-Agent and gets a PowerShell script, which sets up WSL.
// Public: it holds nothing private. It runs the dotfiles tool's own installer pointed at this
// server, and the tool then authenticates with the SSH key.

const REPO = "https://raw.githubusercontent.com/amichaelyu/dotfiles/main";

export function install(request: Request, server: string): Response {
  const powershell = /PowerShell/i.test(request.headers.get("User-Agent") ?? "");
  // Fetched whole before running, so a dropped connection can't run half a script.
  const script = powershell
    ? `$env:DOTFILES_SERVER = '${server}'
Invoke-Expression (Invoke-RestMethod -UseBasicParsing '${REPO}/install.ps1')
`
    : `#!/bin/sh
set -eu
export DOTFILES_SERVER="${server}"
installer=$(curl -fsSL ${REPO}/install.sh)
exec sh -c "$installer"
`;
  return new Response(script, {
    headers: { "Content-Type": "text/plain; charset=utf-8", "Cache-Control": "no-store", Vary: "User-Agent" },
  });
}
