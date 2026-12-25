// One install address for every OS:
//   macOS, Linux:         curl -fsSL https://dotfiles.example.com/install | sh
//   Windows (PowerShell): irm https://dotfiles.example.com/install | iex
// PowerShell is recognised by its User-Agent and gets a PowerShell script, which sets up WSL.
// Public: it holds nothing private. It's the repo's own installer, pointed at this server; the
// tool it installs then authenticates with the SSH key. The scripts are built into the Worker, as
// GitHub's raw file host rate-limits: after changing them, deploy the server too.
import installPs1 from "../../install.ps1";
import installSh from "../../install.sh";

export function install(request: Request, server: string): Response {
  const powershell = /PowerShell/i.test(request.headers.get("User-Agent") ?? "");
  // In braces, so sh reads all of it before running any: a dropped connection can't run half.
  const script = powershell
    ? `$env:DOTFILES_SERVER = '${server}'\n${installPs1}`
    : `#!/bin/sh\n{\nexport DOTFILES_SERVER="${server}"\n${installSh}\n}\n`;
  return new Response(script, {
    headers: { "Content-Type": "text/plain; charset=utf-8", "Cache-Control": "no-store", Vary: "User-Agent" },
  });
}
