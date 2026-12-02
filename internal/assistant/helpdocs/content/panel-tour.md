---
title: "Find your way around the panel"
description: "A map of the dashboard: the server list, what a server's own page shows, every section in its rail, and the account pages around it."
category: "Getting started"
panelPath: "Dashboard"
date: 2026-08-14
updated: 2026-10-08
related: [manage-worlds, backups-restore, server-settings, wallet-billing]
---

The panel has two layers: the top nav (account-wide pages) and a single server's own page (everything about that one server). This is a map of both, one line per part, with a link to what covers it in full.

## The server list

**Servers**, the first link in the top nav, lists every server on the account as a card (hostname, status, core and version, RAM, plan, region), and clicking one opens its own page. **New server** starts the create flow; with no servers yet, the same flow is offered from an empty state instead of a grid. A **Guided / Classic** switch sits above it: Classic is the full form, Guided lays the same choices out as a crafting table with recipes (SMP with friends, Hardcore, Creative build, Modded, Modpack, Network) that fill the slots for you. Any slot a recipe fills can still be changed, and both submit the same thing. The choice is remembered in your browser.

## A server's page

At the top, one row: the server's name and status, its address (plus a second, Bedrock one once crossplay is enabled; see [Connect and share your server](/help/connect-and-share)), and its controls. Only a running **metered** server also gets a cost line there, "Live — billing for active GB-hours": a **flat** server is billed per UTC day it runs, not per GB-hour (see [wallet-billing](/help/wallet-billing) and [change-ram-plan](/help/change-ram-plan)), and a **free** server never draws from the wallet, so neither shows one. Under that row, one line lists the fixed facts (core and version, memory, region, and plan with how it bills), with a link to Settings; the plan itself switches from the top row's ⋯ menu (owner-only). Next to the controls, **Ask about this server** opens the AI assistant, which reads the server and makes the changes you ask for (not on Velocity proxies). See [Ask about this server](/help/server-assistant).

Below that line is the live panel. While the server is running (and while it's installing), it shows TPS/MSPT and player counts for cores that report them, plus RAM and CPU with short history graphs when there's a live reading. When there isn't one, the same spot says "No live metrics yet". The status chip shows either way. A Velocity proxy never gets TPS/MSPT, only RAM/CPU, since it has no world tick to measure, and its RAM tile is the container reading rather than JVM heap. When the server is sleeping, starting, stopping, or has failed to start, this area shows that status instead, never a stale reading held over from the last run. While it starts, this area shows which boot step it's on. If you started it from the panel and leave its page open, the panel plays a short chime when it comes up (your browser has to allow sound on the page, which it does once you've clicked or tapped anywhere on it, and Start counts). If you're in another tab of a desktop browser, it also retitles this one **● Ready**. The **Sound on / Sound off** button next to the timer turns the chime off, remembered in your browser.

Below the live panel is the **section rail**: a vertical list on the left, grouped into **Operate**, **Backups & data**, and **Configure**. Every section carries a "?" link straight to its own article.

## Operate

- **Console**: live container output plus an RCON command box. → [Use the server console](/help/server-console)
- **Files**: a browser file manager for the server's data directory. → [Manage server files](/help/manage-files)
- **Worlds**: switch the active world or delete one; bringing in a world archive you already have is a separate flow. → [Manage worlds](/help/manage-worlds), [Import an existing world](/help/import-world)
- **Players**: whitelist, ops, bans, and who's online right now. → [Manage players, whitelist and ops](/help/players-whitelist-ops)
- **Plugins** / **Mods**: same section, labeled by core (Plugins on Paper/Purpur, Mods everywhere else); not shown at all on Vanilla or while a server is still installing. → [Install plugins and mods](/help/install-plugins-mods)

## Backups & data

- **Backups**: manual and automatic backups of the server's data directory; download or restore any of them. → [Back up and restore your server](/help/backups-restore)
- **Schedules**: cron-scheduled restarts, RCON commands, or backups. → [Set up scheduled tasks](/help/schedules)
- **Database**: a MySQL-compatible database for plugins that need one, kept outside `/data`. → [Create a plugin database](/help/mysql-database)

## Configure

- **Network**: only on a Velocity proxy server; attaches your other servers to it and routes players between them. A server that's a *backend* in someone else's network doesn't get this section; it shows a small "In a network" badge near its name instead. → [Server networks (Velocity proxy)](/help/server-networks)
- **Settings**: General, Version & world, Properties, Alerts, Public page, Danger. → [Configure server settings](/help/server-settings). The rest each have their own article: Resources (hidden on the free plan) → [Change your server's RAM plan](/help/change-ram-plan), Wake on join → [Wake-on-join and hibernation](/help/wake-hibernate), Extra ports / Bedrock crossplay (plain Paper or Purpur only, no modpack) / External backend → [Connect and share your server](/help/connect-and-share), SFTP access → [Manage server files](/help/manage-files).
- **Discord**: bind a server to a Discord guild for a chat bridge, `/whitelist`, and `/status`; open to any account member, not owner-restricted. → [Bind a server to Discord](/help/discord-bridge)
- **Audit**: a timeline of actions taken on this server, with its own confirmed gaps. → [Audit log: who did what](/help/audit-log)

## The account pages

These live in the top nav, not on any one server's page, and three of the four are owner-only:

- **Wallet**: balance, top-ups, auto top-up, spend cap, and the ledger. Owner-only; a Member doesn't see the link. → [Wallet: top-ups, auto top-up, spend cap and the ledger](/help/wallet-billing)
- **Members**: invite teammates, set roles, revoke access. Also owner-only. → [Team members: invites, roles and access](/help/team-members)
- **API keys**: long-lived keys for the API and the CLI/MCP tooling built on it. Owner-only, and covered in the developer docs rather than here: [docs.truetick.gg](https://docs.truetick.gg)
- **Profile**: account details (email, verification, server count) and the settings you can change there. A password change, or confirming an email change, ends every session on the account. You can also link or unlink Discord, and under **Danger** you can close the account for good, which opens a pre-filled support request, not an instant delete. It's the one page here every member can open, not just the owner. It has no article of its own yet.
