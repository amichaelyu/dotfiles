# Linux-only shell setup, sourced early from ~/.zshrc.

export PATH="$HOME/.local/bin:$PATH"

# Tools come from mise (see ~/.config/mise/config.toml)
if [ -x "$HOME/.local/bin/mise" ]; then
  eval "$("$HOME/.local/bin/mise" activate zsh)"
fi

# macOS-isms used in aliases and fzf bindings
if command -v wl-copy > /dev/null; then
  export CLIPCOPY="wl-copy"
elif command -v xclip > /dev/null; then
  export CLIPCOPY="xclip -selection clipboard"
elif command -v clip.exe > /dev/null; then # WSL: the Windows clipboard
  export CLIPCOPY="clip.exe"
else
  export CLIPCOPY="cat > /dev/null"
fi
export LS_PREVIEW="ls -1 --color=always"
if ! command -v open > /dev/null; then
  if command -v explorer.exe > /dev/null; then alias open='explorer.exe' # WSL
  else alias open='xdg-open'; fi
fi
command -v pbcopy > /dev/null || alias pbcopy="$CLIPCOPY"
