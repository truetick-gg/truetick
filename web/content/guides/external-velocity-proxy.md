---
title: "How to use a truetick server as a backend for an external Velocity proxy"
metaTitle: "External Velocity proxy: truetick as backend"
slug: external-velocity-proxy
description: "Put a truetick server behind a Velocity proxy on another host: the exact steps, the deterministic public port, and why the proxy needs a full restart."
date: 2026-07-21
updated: 2026-08-16
related: [minecraft-server-network, how-to-make-a-minecraft-server]
steps:
  - "Enable External backend on the truetick server (Settings, flat plan + Paper/Purpur only)"
  - "Copy the box-ip:port address shown"
  - "On the truetick server's Files: server.properties online-mode=false"
  - "On the truetick server's Files: config/paper-global.yml velocity forwarding enabled + secret"
  - "Restart the truetick server"
  - "On the external proxy's velocity.toml: add the server and the secret, then fully restart the proxy"
---

If your Velocity proxy runs somewhere **we don't control**, such as a friend's box or a different
host entirely, you can still put a truetick server behind it as a backend. This is different from
[server networks](/guides/minecraft-server-network), where the proxy is also a truetick server.
Here the proxy is external, and truetick's job is just to expose one backend server at a fixed
address the external proxy can dial.

The deterministic external-backend port was built to support this setup. Read the restart note in
Step 4 before you start. It's the one step that looks optional and isn't.

**Requirements:** the truetick server must be on the **Flat** plan (an external proxy can't wake
a sleeping backend) and running **Paper or Purpur** (Velocity's forwarding protocol needs a
Paper-family server; Vanilla/Forge/Fabric don't support it).

## Step 1: enable External backend on the truetick server

Open the truetick server → **Settings** → **External backend**. If the toggle is disabled, the
panel tells you why (wrong plan, or not a Paper/Purpur server).

Turn it on. The panel shows a **dial address** like `203.0.113.9:33000`. This is the fixed
`<box-ip>:<port>` the external proxy will connect to. Copy it; you'll need it in Step 4.

This address is **deterministic**: it doesn't depend on the server's hostname or which node it's
on, and it won't change on its own. The external proxy dials the port directly, so nothing on our
side needs to know or trust the proxy's own configuration.

## Step 2: turn off the backend's own auth in server.properties

On the truetick server, open **Files → server.properties** and set:

```
online-mode=false
```

The external proxy does the Mojang authentication and forwards the verified identity to the
backend. The backend must not also try to authenticate the connection itself, or it rejects the
forwarded session.

## Step 3: enable Velocity forwarding and set the secret in paper-global.yml

Still in **Files**, open **config/paper-global.yml** and set, under `proxies.velocity`:

```yaml
proxies:
  velocity:
    enabled: true
    online-mode: true   # must match the online-mode in the EXTERNAL proxy's own velocity.toml
    secret: "paste the EXTERNAL proxy's forwarding.secret here"
```

This secret does **not** come from truetick. It's the `forwarding.secret` file that already exists
on the external proxy's own install (Velocity creates it automatically the first time it starts).
Copy that exact value in. If it doesn't match byte-for-byte, the backend rejects the proxy's
forwarded connections.

**Don't copy `online-mode: true` blindly. Check the external proxy's own `velocity.toml`
first.** PaperMC requires this value to match the `online-mode` setting in *that* file exactly; it
is not a constant. It's a different setting from `server.properties online-mode=false` in Step 2,
and the two don't contradict each other. Step 2 stops the backend doing its own Mojang auth, while
this setting tells the backend whether to trust an online (premium) or offline (cracked) identity
from the proxy. Most external proxies are premium (`online-mode = true` in `velocity.toml`), so
`true` is the common case. If the external proxy you don't control was set up for offline/cracked
players, its `velocity.toml` will say `online-mode = false`, and this backend setting must say the
same. A mismatch doesn't error loudly; players from that proxy just get rejected on login.

Restart the truetick server so both files take effect.

## Step 4: point the external proxy at the backend and restart it fully

On the **external proxy's** `velocity.toml` (not on truetick; this file lives on the other
host):

```toml
player-info-forwarding-mode = "modern"

[servers]
truetick = "203.0.113.9:33000"   # the dial address from Step 1

try = ["truetick"]
```

Use the exact `<box-ip>:<port>` you copied in Step 1. `try` is what tells Velocity which server a
player lands on first, so add the name you used in `[servers]`.

> **After editing `velocity.toml`, do a full restart of the external proxy rather than a hot
> reload.** Some proxies don't reliably apply server-list or forwarding changes without a
> restart. Stop the proxy process and start it again (not `/reload`, not `/velocity reload`)
> after any `velocity.toml` change.

## Troubleshooting

- **Player lands on the wrong server, or nothing changes after editing `velocity.toml`**: check
  whether you used `/reload` instead of a full restart. See the note above, then stop and start the
  proxy process.
- **"This server requires you to connect with Velocity"**: the backend's forwarding isn't
  enabled, or the secret doesn't match. Recheck Step 3 (`proxies.velocity.enabled: true` and
  `secret:` set to the *external* proxy's `forwarding.secret`), then restart the backend.
- **"Backend server is online-mode!"**: `server.properties` still has `online-mode=true` on the
  truetick backend. Set it to `false` (Step 2) and restart.
- **Client gets kicked with a version message, or can't connect at all**: the client's Minecraft
  version doesn't match the backend's. Either match versions, or install ViaVersion on the
  external proxy.
- **"Unable to connect to server" / "Connection reset" in the proxy console**: the proxy can't
  reach `<box-ip>:<port>` at all. Double-check you copied the exact dial address from Step 1 (not
  an old hostname, not the truetick server's regular connect address), and confirm the truetick
  server is running. A stopped Flat server has nothing listening on that port.
- **Wrong port, or "it worked yesterday, not today"**: the dial address is now deterministic and
  doesn't change. If it doesn't match what's in `velocity.toml`, re-copy it from Settings rather
  than reusing an old value.

## Good to know

- **The port is public.** Unlike a truetick-to-truetick server network, this address is reachable
  from the internet, because an external host has to be able to dial in. The **forwarding secret is
  the only thing gating access**: anyone who has both the address and the secret can connect as
  the proxy. Keep the secret private the same way you'd keep any credential private.
- **Flat only, for now.** A sleeping Metered server can't be woken by a proxy we don't control, so
  External backend is gated to Flat.
- **You configure both ends.** Today this is manual on both sides: the truetick backend via
  Files (Steps 2–3), the external proxy via its own `velocity.toml` (Step 4). We plan to automate
  the backend side later; until then, the panel shows you the exact values.
