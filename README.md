# acp-mobile

> **WIP** — Functional and in daily use, but still under active development.
>
> **Security warning:** This exposes ACP agent sessions over HTTP/WebSocket. It has hardening measures (authkey cookies, CSRF via Sec-Fetch-Site, DNS rebinding protection, CSP nonces, rate-limited auth, localhost-only binding) and is designed for use over Tailscale, but it hasn't had a dedicated security review. Be cautious about exposing machines with sensitive data or credentials.

Mobile web UI for [ACP](https://github.com/zed-industries/agent-client-protocol) sessions running through [acp-multiplex](https://github.com/ElleNajt/acp-multiplex).

Discovers all live acp-multiplex sockets on the machine, groups them by project, and lets you chat with any session from your phone.

## Features

- **Session discovery** — automatically finds all active acp-multiplex sockets, groups by project
- **Chat interface** — WebSocket bridge to any session with markdown rendering, streaming, tool call display
- **File browser** — browse and view files from session working directories
- **Auth** — random 256-bit authkey (generated on first run, stored in `~/.acp-mobile/authkey`)
- **Security hardening** — CSRF protection, DNS rebinding protection, CSP headers, XSS-safe markdown

## Phone UI (mobile-ui branch)

The web app (`web/`, embedded with `go:embed`) is a phone-first PWA in the
Nord theme, laid out after [ColliePWA](https://colliepwa.dev):

- **Dashboard** — sessions sorted *needs you* (pending permission, unread
  answer) → working → idle, with the last reply as a preview.
- **Chat** — agent messages rendered as markdown (marked + DOMPurify) with
  KaTeX math (`$…$`, `$$…$$`, `\(…\)`, `\[…\]`), re-rendering only the
  changed block while streaming. Tool calls fold into one-line rows;
  permission requests and the agent's numbered/yes-no questions become tap
  buttons above the composer; a keys pad has Esc/stop, quick replies and the
  agent's slash commands.
- **Gestures** — drag a message left to quote it; a long horizontal swipe
  (or a swipe on the title) pages to the neighbouring session; pull down at
  the top of the dashboard or chat for the sessions waiting on you.
- **Capture** — one tap from every screen: POST `/api/capture` files an
  org entry via `emacsclient` using the target of org-capture template
  `captureKey` (default `"\t"`, the Inbox template).
- **New agent** — POST `/api/spawn {cwd}` starts a Hermes agent-shell in
  the Emacs daemon (deferred with `run-at-time`, never blocks the daemon).
- **Reports** — `GET /api/reports` lists recent `.org` reports;
  `GET /api/org?path=` renders one through Emacs' HTML exporter (babel and
  file-local variables disabled, LaTeX left for KaTeX). Headings fold, a
  contents sheet jumps around, and `.org`/`.md` paths in chat open there.
- **Mark up** — annotate the app's own UI and send it to an agent. Enter
  from the gear sheet, the chat/org ⋯ menus, a long-press on any header, or
  the optional floating pen (Appearance). Pin mode: tap an element to drop a
  numbered pin with a note (▲/▼ widen or narrow the selection); Ink mode
  draws freehand. Next captures the viewport with pins and ink (the Android
  app's `AgentNative.screenshot` bridge, else a DOM render with
  `vendor/modern-screenshot.js`) and opens the send sheet. POST
  `/api/markup` saves `YYYY-MM-DD-HHMMSS.org` + `.jpg` under `markupDir`
  (default `~/Dropbox/agent-markup`, always listed in Reports, set in code by
  `reportRoots()`) with per-pin selector, role, text, computed styles and the
  theme tokens its CSS rules use, and, if a live session is picked, sends the
  report to it as one ACP `session/prompt` (markdown text block + image block)
  straight over its acp-multiplex socket. Limits: image ≤ 3 MB, ≤ 50 pins,
  notes ≤ 2000 characters (overall ≤ 8000).
- **PWA** — manifest, icons and a service worker that caches only the app
  shell (never `api/`, `files/` or the WebSocket).

All JS, CSS and fonts are vendored under `web/vendor` (marked 15,
DOMPurify 3, KaTeX 0.16, JetBrains Mono latin subset) because the CSP only
allows `'self'`.

### Config (`~/.acp-mobile/config.json`)

```json
{
  "extraPath": [],
  "captureKey": "\t",
  "reportRoots": [
    {"path": "~/src/agent-memory/vps/retros", "markdown": true},
    {"path": "~/.hermes/cache/scratch", "maxAgeDays": 14}
  ],
  "markupDir": "~/Dropbox/agent-markup"
}
```

`ACP_MOBILE_STATE_DIR` overrides `~/.acp-mobile` (authkey, link, config),
which is handy for running a second instance next to a live one.

## Setup

```bash
go build -o acp-mobile .
./acp-mobile [port]  # default 8090
```

The server binds to `127.0.0.1` only. On first run it generates an authkey and prints a URL with the key embedded — open that URL to authenticate.

## Session names

acp-mobile shows session names from acp-multiplex. To pass agent-shell buffer names through, set the `ACP_MULTIPLEX_NAME` environment variable when spawning the acp-multiplex process. In agent-shell, this requires injecting it into `:environment-variables` (not `process-environment`) because `acp.el` starts the process lazily:

```elisp
(advice-add 'agent-shell--make-acp-client :around
            (lambda (orig-fn &rest args)
              (let* ((buf (plist-get args :context-buffer))
                     (name-var (when buf
                                 (format "ACP_MULTIPLEX_NAME=%s" (buffer-name buf)))))
                (when name-var
                  (plist-put args :environment-variables
                             (cons name-var (plist-get args :environment-variables))))
                (apply orig-fn args))))
```

## Stopping acp-mobile

Don't use `pkill -f acp-mobile` — on macOS, `-f` can match unrelated processes (confirmed empirically: `pgrep -f acp-mobile` matches claude agent processes). Best guess is that node's `process.title` argv rewriting causes `pgrep -f` to search into environment variable data in `KERN_PROCARGS2`. Use `pkill -x acp-mobile` instead.

## Requirements

- Go 1.21+
- One or more [acp-multiplex](https://github.com/ElleNajt/acp-multiplex) proxies running
