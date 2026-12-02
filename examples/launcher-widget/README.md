# TrueTick launcher widget (example)

A minimal "Sign in with TrueTick" widget for a third-party Minecraft launcher — the kind of
panel Aternos ships in its own launcher integrations: a card with a brand header, "My Servers (n)"
/ "Shared Servers (n)" tabs, a "Create TrueTick Server" button, an honest "No servers yet" empty
state, and a "Manage Servers" button at the bottom.

It is built entirely on `@truetick/sdk`'s device-flow sign-in and `AppClient` (see
[ADR-0084](../../docs/decisions/ADR-0084-sign-in-with-truetick-app-tokens.md)) — no server of its
own, no secret, just a static page. `src/widget.ts` has all the logic; `src/main.ts` is the ~10
lines that wire it into a page.

## What it shows and doesn't show

- **My Servers** — servers the signed-in player owns.
- **Shared Servers** — servers they were invited to, as a `member` or a `limited` collaborator.
  The API does not say whose account a shared server belongs to, so the row shows no owner.
- A server with an empty `address` is a private backend of a server network: it has no public
  address of its own, so the row says "Join via network" (join through the network's proxy)
  instead of showing an address with a Copy button.
- Player counts are only ever what the API actually reports: `playersOnline === undefined` renders
  as `—`, never a guessed number — see `STATE_LABEL`/`playersLabel` in `src/widget.ts`.
- The token is scoped to two read-only calls — `whoAmI` and `listMyServers` — of which this widget
  uses `listMyServers`. It cannot create, delete, or configure a server; "Create TrueTick Server"
  and "Manage Servers" just open truetick.gg in the browser.
- **"Sign out" only forgets the token locally** (it removes it from this launcher's storage). The
  token itself stays valid until the player revokes it on truetick.gg under
  Profile → Integrations → Connected apps.

## Verification URL safety

The device flow hands back a `verificationUriComplete` that points at the TrueTick **panel**
(`https://truetick.gg/device?...`), never at the API. Before the widget auto-opens it, the pure
function `isTrustedVerificationUrl` (`src/widget.ts`) requires the URL to be `https:` and to have
the exact same origin as `panelOrigin` (an option on `mountWidget`, defaulting to
`https://truetick.gg` / `VITE_TRUETICK_PANEL_URL`). This is what stops a compromised or
misconfigured API response from making the widget open an attacker-controlled or lookalike URL
(e.g. `https://truetick.gg.evil.com/...`, which is a different origin, not a subdomain match). If
the check fails, there is no "Open browser" button at all — the code screen still shows the user
code and the plain-text `verificationUri` so the player can type it in by hand. Only override
`panelOrigin` when testing against a staging panel; never point it at the API's `baseUrl`.

## Try it

1. **Register a `client_id`.** There's no self-service form yet: contact TrueTick support
   ([support@truetick.gg](mailto:support@truetick.gg)) to register one. You'll get back a `client_id` and the scope it's allowed to request.
2. `cp .env.example .env` and set:
   ```
   VITE_TRUETICK_CLIENT_ID=<your client_id>
   ```
   (Optional: `VITE_TRUETICK_API_URL=` to point at a non-production API, e.g. a local mock or a
   DEV box. Optional: `VITE_TRUETICK_PANEL_URL=` — only for a staging panel, see "Verification URL
   safety" above.)
3. ```
   npm i
   npm run dev
   ```
4. Open the page, click "Sign in with TrueTick", enter the code shown at the printed
   verification URL, approve, and the widget lists your servers.

## Running the tests / build

```
npm i
npm test        # vitest, jsdom — renders each state (signed-in, empty, unknown player count)
npm run build   # tsc --noEmit && vite build
```

## Using this in an Electron launcher

This example runs the widget straight in a browser tab for simplicity, which means it uses
`window.open` and `localStorage`. Neither is right for a real Electron app:

- **Opening URLs:** don't call `window.open` from the renderer. Expose an `openUrl` function from
  your preload script over `contextBridge`/IPC that calls `shell.openExternal(url)` in the main
  process, and pass that as `openUrl` to `mountWidget` instead of the one in `src/main.ts`.
- **Storing the token:** `localStorage` here is demo-only — it's plain, script-readable storage on
  disk. In Electron, encrypt the token in the main process with `safeStorage.encryptString` (from
  `electron`), store the ciphertext (e.g. in a small JSON file via `app.getPath("userData")`), and
  pass it to the renderer over IPC. Never put the token in `localStorage` or an env var that ships
  in the packaged app.
- The rest of `src/widget.ts` — `renderSignedOut`, `renderCode`, `renderSignedIn`, `renderError`,
  and the DOM built from `createElement`/`textContent` — is plain DOM and works unchanged inside an
  Electron `BrowserWindow` renderer.

## What the token can and can't do

The `tta_` token this widget obtains is scoped to the app, not the account (see ADR-0084):

- It **can**: identify the signed-in player (`whoAmI`) and list their servers, owned and shared
  (`listMyServers`) — nothing else. Every other endpoint returns `permission_denied` for this token
  type, by design.
- It **can't**: create, delete, start/stop, or reconfigure a server, read files, manage billing, or
  see anything beyond what `ListMyServers` already returns (no `alert_webhook_url` or other
  account-internal fields). It is not a substitute for the account's `ttk_` API key.
- The player can revoke it at any time under Profile → Integrations → Connected apps on
  truetick.gg, which is why the widget treats a `401 unauthenticated` response as "clear the token, show signed out" —
  see `mountWidget` in `src/widget.ts`.
- A `503`/`429` from the API is treated as transient, not a revoke: the token is kept and the
  widget shows a retry, not a sign-out.
