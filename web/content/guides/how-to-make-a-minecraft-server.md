---
title: "How to make a Minecraft server (2026 guide)"
slug: how-to-make-a-minecraft-server
description: "A plain-English guide to making a Minecraft server: self-hosting vs a provider, picking Paper or Fabric, RAM by player count, and getting friends connected."
date: 2026-07-01
updated: 2026-09-23
related: [aternos, what-is-tps-and-mspt]
steps:
  - "Decide: self-host on your PC or use a hosting provider"
  - "Pick your server software (Vanilla, Paper, Purpur, or a Fabric/Forge modpack)"
  - "Choose RAM for your player count and content"
  - "Create the server and set the version"
  - "Share the address and invite your friends"
---

Making a Minecraft server isn't hard, but a handful of early decisions are annoying to undo later: self-host or pay for hosting, Vanilla or a plugin-friendly fork, and how much RAM to give it. This guide goes through them in order and doesn't assume you already know the jargon.

## Step 1: self-host on your PC, or use a hosting provider?

This is the first decision, and both options come with trade-offs.

**Self-hosting** means running the Minecraft server software on your own computer.

- **Cost:** free, aside from electricity. You already own the hardware.
- **Port forwarding:** to let friends connect from outside your home network, you'll need to forward TCP port 25565 on your router to your PC's local IP, and either note your public IP or set up a free dynamic-DNS service if your ISP rotates it. This is the step that trips up most first-timers. Router UIs vary wildly, and some ISPs use carrier-grade NAT, which blocks inbound connections entirely and can't be fixed with any router config.
- **Uptime:** the server is only up while your PC is on and the server process is running. If you go to sleep or close your laptop, everyone gets disconnected. Fine for a Saturday-afternoon session with people who are all online at once; awkward for an SMP where people log in at different times across the week.
- **Performance:** your gaming PC's CPU is often *better* per-core than a budget hosting box, but it's also doing everything else you use the PC for at the same time.

**A hosting provider** runs the server on their hardware, always reachable at a domain or IP they give you.

- **Cost:** anywhere from free (with trade-offs) to a few dollars a month, depending on the host and how much RAM/CPU you need.
- **Port forwarding:** none. The host already has a public address, and you just share it.
- **Uptime:** the server can be reachable whenever a host process is running, independent of whether your own PC is on. Some hosts hibernate an idle server and wake it back up automatically when a player connects, which trades a short reconnect delay for not paying to keep an empty server running around the clock.
- **Performance:** varies by host and price tier. Check this before you commit, because "8 GB of RAM" doesn't tell you whether the CPU behind it is dedicated to your server or shared with a dozen other people's servers during peak hours.

**Rule of thumb:** self-host for a one-off build session with people who are all online together right now. Use a host once you have a recurring group, people in different time zones, or you're tired of babysitting your router.

## Step 2: pick your server software

"Minecraft server" isn't one piece of software. There are several, and the one you pick determines what you can install later.

- **Vanilla** is the official server jar from Mojang. It has no plugins or mods and runs the game as shipped. It's the simplest option, and the only one guaranteed to behave identically to singleplayer.
- **Paper** is a high-performance fork of the Bukkit/Spigot lineage. It runs the same worlds and the same game as Vanilla but adds a **plugin API** (server-side add-ons, so no one needs to install anything client-side) and a long list of performance and stability patches. Paper is the default choice for most serious servers today: SMPs that want a couple of quality-of-life plugins, anti-grief tools, or better tick performance out of the box.
- **Purpur** is a fork of Paper that adds extra configuration knobs (mob AI behavior, gameplay tweaks, more granular performance settings) on top of everything Paper already does. It's plugin-compatible with Paper, so if you outgrow Paper's defaults but don't want to touch mods, Purpur is the next step up.
- **Fabric** and **Forge** (and its actively-maintained continuation, **NeoForge**) are *modding* platforms, not plugin platforms. Mods change the game itself with new blocks, new mechanics and sometimes new dimensions, and everyone connecting needs the matching mod loader and mod files installed client-side too. Fabric tends to be lighter-weight and is often the first platform to support a brand-new Minecraft version; Forge/NeoForge has the deeper, longer-established catalog, especially for older or larger modpacks. If you're installing a modpack (a curated bundle of mods from a site like Modrinth or CurseForge), the modpack's page will tell you which loader it needs. You don't choose Fabric vs. Forge in the abstract; the pack chooses for you.

If you're not installing plugins or mods, Vanilla is fine. If you want a couple of plugins or better performance, go Paper. If you want mods, the modpack tells you the loader. If you already know which modpack you want, the [modpacks catalog](/modpacks) shows how each runs on a hosted server with automatic install.

For the performance numbers that tell you whether any of this is running smoothly, see [what TPS and MSPT mean and how to read them](/blog/what-is-tps-and-mspt). In short, your server should hold **20 TPS**. If it's dropping and the bottleneck is CPU, more RAM alone won't fix it, though a lot of people assume it will.

## Step 3: how much RAM do you actually need

RAM requirements depend far more on **what's running** than on raw player count. A modded server with two players can need more memory than a twenty-player Vanilla server. Treat this table as a starting point rather than a guarantee, and adjust upward if you're seeing memory-related slowdowns:

| Setup | Players | RAM (rough guide) |
|---|---|---|
| Vanilla / Paper, no plugins | 1–5 | 2–4 GB |
| Paper + a handful of plugins | 5–10 | 4–6 GB |
| Paper/Purpur, busy SMP + plugins | 10–20 | 6–8 GB |
| Light modpack (Fabric, small mod list) | 1–5 | 6–8 GB |
| Heavy modpack (Forge/NeoForge, large mod list) | 1–10 | 10–16 GB |

Two things to know before you pick a number. First, giving a server *more* RAM than it needs doesn't make it faster. Minecraft's tick loop is single-threaded, so extra memory mostly sits idle. Second, modpacks are the exception to "more players = more RAM". The mod list itself tends to drive memory use more than the player count does, because every player's client is loading the same large set of mod data whether there are two of them or twenty.

## Step 4: create the server and set the version

The exact steps differ slightly depending on the path from Step 1.

**Self-hosting:**
1. Install a matching Java version for the Minecraft version you want (recent versions need recent Java releases, so check the version's requirements before downloading).
2. Download the server jar (Vanilla from Mojang's official site, or Paper/Purpur/Fabric/Forge from their respective project pages) for the version you want to run.
3. Run it once to generate the folder structure, then open `eula.txt` and set `eula=true` to accept Mojang's EULA. The server won't start until you do.
4. Set memory flags when launching, e.g. `java -Xmx6G -Xms6G -jar server.jar nogui` for a 6 GB allocation.
5. Forward port 25565 on your router (see Step 1) and start the server.

**Hosting provider:** most hosts collapse this into a form. You pick the RAM tier, pick the server software and version from a dropdown and click create, and the server is provisioned for you with the address ready to share. TrueTick, for example, works this way and offers both a metered plan and a flat always-on plan. Metered bills by the hour the server is awake, including the idle wait after the last player leaves. Once that wait runs out, the server sleeps at $0 cost and wakes automatically the moment someone joins, which is worth it if your group only plays a few evenings a week. Flat keeps the server up around the clock and bills it per UTC day it runs, players or not, and a day it stays stopped isn't charged. That suits a group that's online at unpredictable times and doesn't want any wake delay. See [pricing](/pricing) for the numbers, or [our comparison](/compare/aternos) for how that compares to a free host like Aternos.

Whichever route you take, pick the Minecraft version deliberately: everyone connecting needs a client on the *same major version* (a 1.21 client can't join a 1.20 server), and if you're installing a modpack, the pack dictates the version for you.

## Step 5: share the address and invite your friends

Self-hosted: give friends your public IP (or dynamic-DNS hostname) and the port if it's not the default 25565. Hosted: you're usually handed a ready-made address (often a subdomain) the moment the server is created. Copy it into Minecraft's multiplayer "Add Server" screen and you're in.

Either way, do one test join yourself before telling everyone else it's ready, from a *different* network if you can (mobile data works). It's the fastest way to catch a port-forwarding or firewall issue before your friends hit it.

## FAQ

**Is making a Minecraft server free?** Self-hosting costs nothing beyond electricity you're already paying for. Free hosting tiers exist too (Aternos is the best-known) with trade-offs like shared hardware and startup queues; see the [Aternos comparison](/compare/aternos) for specifics. Paid hosts charge a flat rate or meter by the hour the server is running. TrueTick offers both: metered by the hour the server is awake, or flat, billed for each UTC day it runs. You pick per server.

**How much RAM do I actually need?** Use the table above as a starting point. For a small Vanilla or Paper server with a handful of friends, 2–4 GB is typically enough; modded servers need more regardless of player count because of the mod data itself.

**What's the difference between a plugin and a mod?** Plugins (Paper/Purpur) run only on the server, so nobody installs anything to join. Mods (Fabric/Forge/NeoForge) change the game itself, so every connecting player needs the same mod loader and mod files installed on their own client.

**Do I need a powerful gaming PC to self-host?** No. Minecraft servers are more CPU-bound than GPU-bound (the server never renders graphics), so a modest, always-on machine is often a better fit than a gaming rig you turn off at night.

**Can I switch server software later?** Vanilla to Paper/Purpur is generally a safe upgrade, because Paper reads the same world files. Moving to or from a modded loader (Fabric/Forge) is riskier, since mods can add data to the world that isn't recognized once removed. Back up your world first, whichever direction you're going.

**Why does my server say "Can't keep up"?** That message means a tick took longer than its 50 ms budget, so the world is falling behind real time. It's usually a CPU or plugin/mod problem rather than a RAM problem; see [what TPS and MSPT mean](/blog/what-is-tps-and-mspt) for how to diagnose it.
