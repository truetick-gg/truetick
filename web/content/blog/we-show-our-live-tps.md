---
title: "We show our live TPS. Here's why that's still rare."
metaTitle: "Why live TPS is still rare in hosting"
description: "TrueTick puts live TPS and MSPT on your dashboard and refuses to oversell cores. Here is how that works under the hood, and why it is rare."
date: 2026-06-06
---

Every Minecraft host says they're fast. Surprisingly few put the one number that proves it front and center: **your server's live TPS**. We built TrueTick around showing it, and around the engineering that makes it safe to show.

## The incentive problem

Tick metrics (TPS and MSPT) measure what a player experiences. They also expose the core trick of budget hosting: selling the same CPU core to several customers and hoping they don't all play at once.

A host that overcommits cores **cannot** put live TPS on every customer's dashboard, because prime time would turn it into a wall of red. So budget dashboards tend to show CPU% and RAM bars instead, the sales page says "blazing fast NVMe", and the tick rate stays politely out of sight. (To be fair, some hosts do surface tick data: [Exaroton](https://support.exaroton.com/hc/en-us/articles/12566174731037-Lags) and [Aternos](https://support.aternos.org/hc/en-us/articles/12562176027549-Lags) both show TPS on the server page. Showing the number and overselling the core don't mix, which is the point.)

We went the other way: if the numbers are good, we show them, and if showing them forces us to keep them good, even better. The metric becomes the contract.

## How it works on TrueTick

Nothing exotic, just plumbing:

- **Data from the running server.** We poll every running server over RCON, every five seconds. On Paper, Purpur, Vanilla and Fabric from Minecraft 1.20.3 we read the world's own tick counter, and the rate is the counter's delta over the seconds that elapsed. That makes it a measurement rather than an inference from how long the average tick took. (Those two disagree: a server can average 48.9 ms per tick, inside the 50 ms budget, and still be delivering 17.55 TPS. We measured that on a customer's server in July 2026, and it is why the formula changed.) Forge and NeoForge report an achieved rate themselves, and that is the number we show there. We don't show estimates or synthetic benchmarks.
- **The tail as well as the average.** Where the core prints percentiles, the panel shows p95 tick time next to the mean, because that is where stutter lives, along with the core's own "can't keep up" verdict, quoted as the core's verdict rather than folded into ours.
- **Staleness gating.** A number is only shown as "live" if it's fresh. If a server stops reporting (it's starting up, hibernating, or something's wrong), the dashboard says so instead of displaying a stale "20.0". An old number presented as current would mislead you.
- **Empty states that stay empty.** A sleeping server shows no TPS, because a sleeping server has no TPS. The panel leaves that space empty instead of filling it with something decorative.
- **A guaranteed CPU share, checked by the platform.** Every active server gets a CPU share reserved for it, and the platform refuses to start more servers than the node can carry. When we're full, the panel tells you so, and creating and starting are blocked with a clear message. The scheduler won't place a server it can't give its share.

That last point matters more than the dashboard. Displaying metrics is the easy part. What counts is what the system *does* when a metric is about to go bad, and ours stops selling.

## Why metered billing makes this sustainable

There's a structural reason we can afford this and flat-fee hosts struggle to: **metered billing**. On TrueTick you pay for the hours your server is awake. A sleeping server costs you nothing and costs us almost nothing. We don't need to oversell sleeping capacity to be viable, because we never charged you for sleep in the first place.

Flat-fee economics push the other way: the profit is in customers who pay monthly and barely play, and the temptation is to stack as many of them per core as possible. The lag you've felt at 8pm on cheap hosts is that temptation, realized.

## Hold us to it

This post is a standing invitation. When your TrueTick server is running, open the dashboard and watch the TPS line during your busiest evening, or scroll back through the 24-hour history and check last night. If we ever fail to keep that number where it should be, you'll see it without having to open a ticket.

That's the whole idea: you don't have to trust us, because you can **watch us**.
