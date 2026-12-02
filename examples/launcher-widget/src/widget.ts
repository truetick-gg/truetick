import { signInWithDevice, AppClient, TrueTickError, type DevicePrompt, type MyServer } from "@truetick/sdk";

/**
 * Human labels for server states as reported by the TrueTick API
 * (`MyServer.state`). An unrecognized state is shown as-is (the raw string)
 * rather than guessed at — that keeps the widget honest when the platform
 * adds a state this example hasn't been updated for yet.
 */
export const STATE_LABEL: Record<string, string> = {
  hibernated: "Sleeping",
  starting: "Starting",
  running: "Online",
  stopping: "Stopping",
  installing: "Installing",
  install_failed: "Install failed",
  start_failed: "Start failed",
};

const stateLabel = (state: string): string => STATE_LABEL[state] ?? state;

/** `playersOnline === undefined` means the API has no live reading — show an honest "—", never a guessed number. */
const playersLabel = (n: number | undefined): string => (n === undefined ? "—" : `${n} online`);

const clear = (el: HTMLElement) => {
  while (el.firstChild) el.removeChild(el.firstChild);
};

const el = <K extends keyof HTMLElementTagNameMap>(
  tag: K,
  opts?: { className?: string; text?: string },
): HTMLElementTagNameMap[K] => {
  const node = document.createElement(tag);
  if (opts?.className) node.className = opts.className;
  if (opts?.text !== undefined) node.textContent = opts.text;
  return node;
};

const header = (title: string): HTMLElement => {
  const band = el("div", { className: "tt-header" });
  band.appendChild(el("span", { className: "tt-brand", text: title }));
  return band;
};

/** Signed-out card: brand header + a single "Sign in with TrueTick" button. */
export function renderSignedOut(root: HTMLElement, onSignIn: () => void): void {
  clear(root);
  const card = el("div", { className: "tt-card" });
  card.appendChild(header("TrueTick"));
  const body = el("div", { className: "tt-body" });
  const button = el("button", { className: "tt-button tt-button-primary", text: "Sign in with TrueTick" });
  button.type = "button";
  // Disable synchronously on click (not just after the async sign-in kicks off) so a fast
  // double-click can't fire onSignIn twice before mountWidget's own re-entrancy guard is set.
  button.addEventListener("click", () => {
    button.disabled = true;
    onSignIn();
  });
  body.appendChild(button);
  card.appendChild(body);
  root.appendChild(card);
}

/**
 * Device-code screen: shows the user code and lets them open the browser or cancel.
 * `onOpen` is `null` when the API's verification URL didn't pass `isTrustedVerificationUrl` — in
 * that case there is no "Open browser" button at all, only the code and the plain-text
 * `verificationUri` fallback so the player can type it in by hand.
 */
export function renderCode(
  root: HTMLElement,
  prompt: DevicePrompt,
  onOpen: (() => void) | null,
  onCancel: () => void,
): void {
  clear(root);
  const card = el("div", { className: "tt-card" });
  card.appendChild(header("TrueTick"));
  const body = el("div", { className: "tt-body" });
  body.appendChild(el("p", { className: "tt-instructions", text: "Enter this code in your browser" }));
  body.appendChild(el("div", { className: "tt-code", text: prompt.userCode }));
  body.appendChild(el("p", { className: "tt-verification-uri", text: prompt.verificationUri }));

  const actions = el("div", { className: "tt-actions" });
  if (onOpen) {
    const openButton = el("button", { className: "tt-button tt-button-primary", text: "Open browser" });
    openButton.type = "button";
    openButton.addEventListener("click", onOpen);
    actions.appendChild(openButton);
  }
  const cancelButton = el("button", { className: "tt-button tt-button-outline", text: "Cancel" });
  cancelButton.type = "button";
  cancelButton.addEventListener("click", onCancel);
  actions.appendChild(cancelButton);
  body.appendChild(actions);

  card.appendChild(body);
  root.appendChild(card);
}

/** Honest transient-error state: we could not reach the API, but we did NOT drop the token (a 503/429 is not "signed out"). */
export function renderError(root: HTMLElement, message: string, onRetry: () => void): void {
  clear(root);
  const card = el("div", { className: "tt-card" });
  card.appendChild(header("TrueTick"));
  const body = el("div", { className: "tt-body" });
  body.appendChild(el("p", { className: "tt-error", text: message }));
  const retryButton = el("button", { className: "tt-button tt-button-primary", text: "Retry" });
  retryButton.type = "button";
  retryButton.addEventListener("click", onRetry);
  body.appendChild(retryButton);
  card.appendChild(body);
  root.appendChild(card);
}

export type ServerTab = "my" | "shared";

export interface SignedInData {
  my: MyServer[];
  shared: MyServer[];
}

export interface SignedInUI {
  tab: ServerTab;
  onTab: (tab: ServerTab) => void;
  onCreate: () => void;
  onManage: () => void;
  onSignOut: () => void;
}

const renderRow = (server: MyServer): HTMLElement => {
  const row = el("div", { className: "tt-row" });

  const main = el("div", { className: "tt-row-main" });
  main.appendChild(el("div", { className: "tt-row-name", text: server.id }));

  const addressLine = el("div", { className: "tt-row-address" });
  const address = server.address;
  if (address) {
    addressLine.appendChild(el("span", { className: "tt-address-text", text: address }));
    const copyButton = el("button", { className: "tt-copy", text: "Copy" });
    copyButton.type = "button";
    copyButton.addEventListener("click", () => {
      navigator.clipboard?.writeText(address);
    });
    addressLine.appendChild(copyButton);
  } else {
    // A private network backend has no public address of its own (the API
    // sends it empty): players reach it through the network's proxy.
    addressLine.appendChild(el("span", { className: "tt-address-text tt-address-none", text: "Join via network" }));
  }
  main.appendChild(addressLine);

  row.appendChild(main);

  const meta = el("div", { className: "tt-row-meta" });
  meta.appendChild(el("span", { className: "tt-state", text: stateLabel(server.state) }));
  meta.appendChild(el("span", { className: "tt-players", text: playersLabel(server.playersOnline) }));
  row.appendChild(meta);

  return row;
};

/** Signed-in card: tabs for "My Servers" / "Shared Servers", a create button, the list, and footer actions. */
export function renderSignedIn(root: HTMLElement, data: SignedInData, ui: SignedInUI): void {
  clear(root);
  const card = el("div", { className: "tt-card" });
  card.appendChild(header("TrueTick"));

  const body = el("div", { className: "tt-body" });

  const tabs = el("div", { className: "tt-tabs" });
  const myTab = el("button", { className: `tt-tab${ui.tab === "my" ? " tt-tab-active" : ""}`, text: `My Servers (${data.my.length})` });
  myTab.type = "button";
  myTab.addEventListener("click", () => ui.onTab("my"));
  const sharedTab = el("button", { className: `tt-tab${ui.tab === "shared" ? " tt-tab-active" : ""}`, text: `Shared Servers (${data.shared.length})` });
  sharedTab.type = "button";
  sharedTab.addEventListener("click", () => ui.onTab("shared"));
  tabs.appendChild(myTab);
  tabs.appendChild(sharedTab);
  body.appendChild(tabs);

  const createButton = el("button", { className: "tt-button tt-button-primary tt-create", text: "Create TrueTick Server" });
  createButton.type = "button";
  createButton.addEventListener("click", ui.onCreate);
  body.appendChild(createButton);

  const list = el("div", { className: "tt-list" });
  const servers = ui.tab === "my" ? data.my : data.shared;
  if (servers.length === 0) {
    list.appendChild(el("div", { className: "tt-empty", text: "No servers yet" }));
  } else {
    for (const server of servers) {
      list.appendChild(renderRow(server));
    }
  }
  body.appendChild(list);

  const footer = el("div", { className: "tt-footer" });
  const manageButton = el("button", { className: "tt-button tt-button-outline", text: "Manage Servers" });
  manageButton.type = "button";
  manageButton.addEventListener("click", ui.onManage);
  const signOutButton = el("button", { className: "tt-button tt-button-outline", text: "Sign out" });
  signOutButton.type = "button";
  signOutButton.addEventListener("click", ui.onSignOut);
  footer.appendChild(manageButton);
  footer.appendChild(signOutButton);
  body.appendChild(footer);

  card.appendChild(body);
  root.appendChild(card);
}

const TOKEN_KEY = "truetick.token";
const CREATE_SERVER_URL = "https://truetick.gg/dashboard/servers/new";
const MANAGE_SERVERS_URL = "https://truetick.gg/dashboard";
const DEFAULT_PANEL_ORIGIN = "https://truetick.gg";

/**
 * True only for an `https:` URL whose origin exactly matches `panelOrigin`. The device flow's
 * `verificationUriComplete` always points at the *panel*, never the API host — this check is what
 * lets the widget decide it's safe to auto-open a URL the API handed back, rather than trusting it
 * unconditionally. A malformed URL, a non-https scheme (`http:`, `javascript:`, `data:`, …), a
 * different host, or a lookalike host (e.g. `truetick.gg.evil.com`, which is its own distinct
 * origin, not a subdomain of `truetick.gg`) are all rejected.
 */
export function isTrustedVerificationUrl(url: string, panelOrigin: string): boolean {
  try {
    const target = new URL(url);
    const allowed = new URL(panelOrigin);
    return target.protocol === "https:" && target.origin === allowed.origin;
  } catch {
    return false;
  }
}

const readToken = (): string | null => {
  try {
    return localStorage.getItem(TOKEN_KEY);
  } catch {
    return null;
  }
};

const writeToken = (token: string): void => {
  try {
    localStorage.setItem(TOKEN_KEY, token);
  } catch {
    // Storage unavailable (private browsing, disabled cookies, …) — the widget still
    // works for this session, it just won't stay signed in across a reload.
  }
};

const removeToken = (): void => {
  try {
    localStorage.removeItem(TOKEN_KEY);
  } catch {
    // Nothing to clear if storage was never reachable.
  }
};

export interface MountOptions {
  clientId: string;
  baseUrl?: string;
  /**
   * Origin the device-flow verification URL must exactly match (with `https:`) before this widget
   * auto-opens it — see `isTrustedVerificationUrl`. Defaults to the production panel. Override
   * this only when testing against a staging panel, never with the API's `baseUrl`.
   */
  panelOrigin?: string;
  /** How the host app opens a URL — a browser `window.open`, or (in Electron) `shell.openExternal` via a preload bridge. */
  openUrl: (url: string) => void;
}

/**
 * Wires the render functions above into a working widget: restores a saved token, signs in via
 * the device flow, lists the user's servers, and re-renders on tab switches, sign-out, and retry.
 *
 * `localStorage` is demo-only (see README) — a real launcher should keep the token out of a
 * script-readable store, e.g. `safeStorage.encryptString` in the Electron main process.
 */
export function mountWidget(root: HTMLElement, options: MountOptions): void {
  const { clientId, baseUrl, openUrl } = options;
  const panelOrigin = options.panelOrigin ?? DEFAULT_PANEL_ORIGIN;
  let tab: ServerTab = "my";
  let signInAbort: AbortController | null = null;

  const showSignedOut = (): void => {
    renderSignedOut(root, () => void signIn());
  };

  const showSignedIn = (token: string, data: SignedInData): void => {
    renderSignedIn(root, data, {
      tab,
      onTab: (nextTab) => {
        tab = nextTab;
        showSignedIn(token, data);
      },
      onCreate: () => openUrl(CREATE_SERVER_URL),
      onManage: () => openUrl(MANAGE_SERVERS_URL),
      onSignOut: () => {
        removeToken();
        tab = "my";
        showSignedOut();
      },
    });
  };

  const loadServers = async (token: string): Promise<void> => {
    try {
      const data = await new AppClient({ token, baseUrl }).listMyServers();
      showSignedIn(token, data);
    } catch (e) {
      if (e instanceof TrueTickError && e.code === "unauthenticated") {
        // The token was revoked or expired server-side — this is the one case where we drop it.
        removeToken();
        showSignedOut();
        return;
      }
      // "unavailable" / "rate_limited" (or any other transient failure) — the token is still
      // good, so we keep it and offer a retry instead of bouncing the user to signed-out.
      renderError(root, "Couldn't reach TrueTick, try again.", () => void loadServers(token));
    }
  };

  const signIn = async (): Promise<void> => {
    // Re-entrancy guard: a second call (double-click racing the async work below, or a click
    // before renderSignedOut's own disable takes effect) is a no-op while one is already in flight.
    if (signInAbort) return;
    signInAbort = new AbortController();
    try {
      const { token } = await signInWithDevice({
        clientId,
        baseUrl,
        signal: signInAbort.signal,
        onCode: (prompt: DevicePrompt) => {
          const trusted = isTrustedVerificationUrl(prompt.verificationUriComplete, panelOrigin);
          renderCode(
            root,
            prompt,
            trusted ? () => openUrl(prompt.verificationUriComplete) : null,
            () => signInAbort?.abort(),
          );
        },
      });
      writeToken(token);
      await loadServers(token);
    } catch {
      // Covers "aborted" (Cancel) and every other sign-in failure (access_denied, expired_token,
      // invalid_client, invalid_scope, bad_response) — none of them leave a token to keep, so the
      // honest state to return to is signed-out.
      showSignedOut();
    } finally {
      signInAbort = null;
    }
  };

  const token = readToken();
  if (token) {
    void loadServers(token);
  } else {
    showSignedOut();
  }
}
