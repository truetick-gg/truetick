---
title: "Change your server's RAM plan"
description: "Resize a metered or flat server's RAM from the panel: what applies immediately, how flat proration works, and why free-plan servers don't have this tab."
category: Configure
panelPath: "Server → Configure → Settings → Resources"
date: 2026-08-14
updated: 2026-10-07
related: [server-settings, wake-hibernate]
---

**The Resources tab does not exist on the free plan.** A free server is fixed at its tier's RAM. There's nothing to resize, so the panel leaves the tab out instead of showing a control that would always refuse you. Switch the server off the free plan first (the owner-only plan control at the top of the server page, separate from Settings, disabled while the server is running) if you want to change its size. The switch itself writes immediately, not on some future billing cycle, and the Resources tab appears as soon as the switch lands and the page reflects it.

On a metered or flat server, **Resources** lets you change RAM in 2 GB steps, from 2 GB up to your account's ceiling (16 GB by default; higher if it's been raised for you). A modded or modpack server has a 4 GB floor. Picking a size fetches a live quote before anything changes. Nothing is applied until you click **Resize**.

## Metered vs. flat: how the price changes

TrueTick's metered plan is billed per GB-hour, metered every 60 seconds. Resizing on metered doesn't prorate anything in either direction: the new size changes what future 60-second ticks bill against, starting whenever the resize takes effect.

Flat is different: it's billed per UTC day it runs. The day's price is charged the first time the hourly billing sweep finds the server running that day, and a day it stays stopped isn't charged. Because the first run of a UTC day pays for the whole day, resizing a flat server needs its own rule, described below.

## Resizing a flat server up

If the server hasn't run yet today, there's nothing to correct. The quote shows no extra charge, and the next time the day's charge is taken, it's taken at the new size.

If the server **has** already run today (today's charge is already posted), an upsize charges the difference immediately, for the remaining time until UTC midnight, rounded down in your favor. The panel shows this before you confirm, as "Charged now for the rest of today: $X". If your balance can't cover it, the whole resize is refused rather than partially applied, and the panel's error names the exact amount and tells you to top up first.

## Resizing a flat server down

There's no refund for today, and the panel says so before you confirm: "No refund for today. Tomorrow bills at the new size." The day you already paid for stays paid at the old (larger) size; the cheaper price starts tomorrow.

## Applying the change

If the server is running, clicking Resize triggers one restart immediately, and the confirmation dialog warns that players are disconnected for about a minute. If it's asleep, nothing restarts right now; the new size is picked up the next time it starts or wakes, and the confirmation dialog says so: "Applies on next start. Nothing restarts now." The dialog goes by the server's state as the page last saw it (the page refreshes every few seconds), while the resize goes by the state at the moment you confirm. A server that finished waking up in between therefore does get the restart.

## Troubleshooting

**No Resources tab.** You're on the free plan (see the note at the top). Nothing is broken and nothing is withheld from you: free servers have no resize path, so there is no tab to show.

**"This node can't fit that size right now."** The node your server lives on doesn't currently have room for the size you picked. Try a smaller size, or contact support.

**"node capacity unavailable. Try again"** The node your server is on didn't answer the capacity check in time (it may be restarting or briefly unreachable), so the Resize button stays disabled. Neither your server nor your balance has changed. In a minute, reload the page and pick the size again (or pick another size, then this one again) to get a fresh check. Choosing the size that's already selected doesn't ask again. If the message stays, contact support. It isn't the same as "This node can't fit that size right now", which means the node answered and has no room. The same message can also come back after you click **Resize**: the resize checks the node again before it applies anything, and nothing is applied or charged when it refuses.

**"insufficient balance… Top up first" when you try to apply.** This only happens on a flat server upsizing on an already-charged day (see above), when the immediate top-up charge exceeds your balance. Top up, then retry.

**"price changed… Review and confirm again."** This is flat-only and concerns the immediate top-up charge. The amount you'd be charged now is higher than the quote on screen showed, because enough time passed between quoting and clicking Resize that the remaining fraction of the day (and so the prorated amount) moved. The pane fetches a fresh quote as soon as this comes back: check the new amount, then click **Resize** again. It's a different message from "This node can't fit that size right now", which is about capacity, not price.

**"this server stores X GB, but the N GB plan includes Y GB of disk…"** Each RAM size comes with its own disk allowance, and a smaller size has a smaller one. If what the server already stores is more than the size you picked allows, the downsize is refused before anything changes, because applying it would only get the server stopped for being over its disk quota a few minutes later. Free up space first (a pregenerated world is the usual culprit: the outer regions of a large `/chunky` run can take tens of GB), or pick a size whose allowance covers what you store. The stored figure is the same disk measurement the server page shows; it is re-measured every few minutes while the server runs.

**Modded/modpack server won't go below 4 GB.** That floor is enforced platform-wide for modded cores and modpacks, not something this server specifically triggered.

**Server is mid-transition.** Resizing is refused while a server is starting or stopping. Wait for it to settle into a stable state and try again.
