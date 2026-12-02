---
title: "TrueTick vs Shockbyte: cheap flat hosting vs metered, never-oversold hosting"
metaTitle: "TrueTick vs Shockbyte — metered vs cheap flat"
slug: shockbyte
competitor: Shockbyte
description: "Shockbyte sells monthly plans from $1.99 and names its CPU, not the cores a plan gets. How metered hosting on a reserved share compares, and when it costs more."
date: 2026-07-01
updated: 2026-11-07
checked: 2026-11-07
sourceDomains: [shockbyte.com]
related: [why-your-minecraft-server-lags-at-8pm, aternos]
---

If you've searched "cheap Minecraft hosting," Shockbyte is probably one of the first names you've seen. It has [run game servers since 2013](https://shockbyte.com/hardware), sells [budget plans from $1.99 a month](https://shockbyte.com/games/budget-minecraft-server-hosting) next to a [premium line from 1 GB up](https://shockbyte.com/games/minecraft-server-hosting), and lists [15 locations across North America, South America, Europe and Asia-Pacific](https://shockbyte.com/hardware). We're a competitor that bills for the hours a server is awake, on a CPU share reserved for it. Every claim about Shockbyte below links to their own site for you to check.

## Who each one is for

**Shockbyte is for the lowest monthly number.** On their budget line [2 GB is $3.99 a month](https://shockbyte.com/games/budget-minecraft-server-hosting). For a 2 GB server that's up all month, that's less than our flat plan's $6.

**TrueTick is for a server that's quiet most of the week**, where paying for the hours it's awake beats paying for the month, and for people who want a CPU share reserved for their server while it runs.

## The comparison

Shockbyte aims for the lowest price for a month of uptime; TrueTick's bill follows the hours a server is awake. **Checked November 2026.** Every Shockbyte cell links to their own site:

| | Shockbyte | TrueTick |
|---|---|---|
| Pricing | [Budget: 1–8 GB, $1.99–$15.99 a month](https://shockbyte.com/games/budget-minecraft-server-hosting); [premium: 1–12 GB at $3.99–$47.99 a month list, 30% off recurring when we checked, and custom plans from 17 GB](https://shockbyte.com/games/minecraft-server-hosting) | Metered: $0.012 per active GB-hour, or flat $3/GB-month if you want always-on |
| Billing | [Monthly, quarterly, semi-annually or annually](https://shockbyte.com/faq) | Metered by the minute the server is awake; flat by the UTC day it runs |
| Pay for idle time? | Yes. [Plans are paid by the period](https://shockbyte.com/faq), and they advertise ["99.9% Uptime"](https://shockbyte.com/games/minecraft-server-hosting) | Metered: only the idle wait before it sleeps (a delay you set per server), then $0 while asleep. Flat: every day it runs |
| CPU | [Their hardware page names a CPU model for each location, but not how many cores a plan gets](https://shockbyte.com/hardware) | A reserved CPU share per running server; admission control refuses a start the node can't back |
| Mods and plugins | [One-click installs for many server types and modpacks; "All of our plans support every modpack"](https://shockbyte.com/faq) | Forge, NeoForge and Fabric from the Modrinth and CurseForge catalogues, plus your own .jar uploads |
| Locations | [15: five in North America, one in South America, five in Europe, four in Asia-Pacific](https://shockbyte.com/hardware) | NA (Canada) and EU (France) |

Our [pricing page](/pricing) doesn't list cores per size either. What we do guarantee is the mechanism: the share a server runs on is reserved while it runs, and admission control refuses to start a server the node can't back. Our benchmark page measures [what oversell costs a Minecraft server](/benchmarks/cpu-oversell).

## Where Shockbyte is the right call

- **The lowest price for a small server that's always up.** [2 GB for $3.99 a month on the budget line](https://shockbyte.com/games/budget-minecraft-server-hosting) is less than our flat 2 GB at $6 a month. On our metered plan, a 2 GB server awake around the clock costs more than either.
- **Your players are in Asia-Pacific or South America.** Shockbyte lists [India, Singapore, Tokyo and Australia in Asia-Pacific, and São Paulo in South America](https://shockbyte.com/hardware). We run NA and EU only.
- **You want support at any hour.** Their [support team is available 24/7](https://shockbyte.com/faq) by ticket and live chat. We answer by email and Discord, and [we don't promise a response time](/contact).
- **You want one predictable bill.** If you don't want to think about hourly metering at all, a flat monthly price is simpler, and metered billing isn't better for every server.

## Where the two differ in our favour

- **A quiet week costs only what it used.** A 2 GB server that's awake five hours a week costs $0.12 that week on the metered plan, and a 4 GB one $0.24; awake time runs until the server hibernates after the last player leaves, a delay you set per server. A Shockbyte plan is [paid by the period](https://shockbyte.com/faq) whether anyone logs in or not.
- **A reserved share instead of a processor name.** Knowing it's a fast CPU doesn't tell you how much of it your server gets at 8 p.m. on a Friday. Here, each running server's share is reserved before it starts. When a node can't back one more, the start is refused, so a new server can't take CPU from the ones already running.

## Verdict

If the lowest monthly price is the deciding factor and your server is small and always on, Shockbyte's budget line is a reasonable, widely-used option. If your server is quiet most of the week and you'd rather pay for the hours it's awake, on a CPU share reserved while it runs, [run the numbers for your server](/minecraft-server-cost) or [create one](/signup) and watch the tick line yourself.
