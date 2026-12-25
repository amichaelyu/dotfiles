// The home page: the install command for each OS, and nothing else.

const STYLE = `
  :root {
    color-scheme: light dark;
  }
  body {
    margin: 0;
    background: light-dark(#fff, #000);
    color: light-dark(#000, #fff);
    font: 14px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  }
  main {
    min-height: 100dvh;
    box-sizing: border-box;
    padding: 24px;
    display: grid;
    align-content: center;
    justify-content: center;
    gap: 20px;
  }
  .row {
    display: grid;
    grid-template-columns: 5rem minmax(0, 1fr) 5rem;
    align-items: baseline;
    gap: 16px;
  }
  span,
  button {
    color: light-dark(#666, #999);
  }
  code {
    font: inherit;
    overflow-wrap: anywhere;
  }
  button {
    font: inherit;
    padding: 4px 0;
    border: 0;
    background: none;
    text-align: right;
    cursor: pointer;
  }
  button:hover,
  button:focus-visible {
    color: inherit;
  }
  @media (max-width: 640px) {
    .row {
      grid-template-columns: 1fr auto;
      gap: 4px 16px;
    }
    code {
      grid-row: 2;
      grid-column: 1 / -1;
    }
  }
`;

const SCRIPT = `
  for (const button of document.querySelectorAll("[data-copy]")) {
    let timer;
    button.addEventListener("click", async () => {
      let text = "Copied";
      try {
        await navigator.clipboard.writeText(button.dataset.copy);
      } catch {
        // Blocked by the browser: select the command so it can be copied by hand.
        getSelection().selectAllChildren(button.previousElementSibling);
        text = "Selected";
      }
      button.textContent = text;
      clearTimeout(timer);
      timer = setTimeout(() => (button.textContent = "Copy"), 1500);
    });
  }
`;

const escape = (s: string) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/"/g, "&quot;");

export function page(server: string): Response {
  const sh = `curl -fsSL ${server}/install | sh`;
  const rows = [
    ["macOS", sh],
    ["Linux", sh],
    ["Windows", `irm ${server}/install | iex`],
  ].map(
    ([os, command]) => `<div class="row">
  <span>${os}</span>
  <code>${escape(command)}</code>
  <button type="button" data-copy="${escape(command)}" aria-label="Copy the ${os} command">Copy</button>
</div>`,
  );
  const html = `<!doctype html>
<html lang="en">
<head>
<meta charset="UTF-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<meta name="color-scheme" content="light dark" />
<meta name="robots" content="noindex" />
<title>dotfiles</title>
<style>${STYLE}</style>
</head>
<body>
<main>
${rows.join("\n")}
</main>
<script>${SCRIPT}</script>
</body>
</html>
`;
  return new Response(html, { headers: { "Content-Type": "text/html; charset=utf-8" } });
}
