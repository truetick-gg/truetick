import "server-only";
import { headers } from "next/headers";

const UMAMI_URL = process.env.UMAMI_INTERNAL_URL || "http://127.0.0.1:3001";

function websiteId(): string {
  return process.env.NEXT_PUBLIC_UMAMI_WEBSITE_ID ?? "";
}

/**
 * Server-side event (e.g. signup happens in a server action whose redirect would
 * kill a client-side track). Forwards the visitor's UA/IP so Umami attributes it.
 * Awaited but failure-safe: analytics must never break the flow.
 */
export async function trackServerEvent(name: string, url = "/signup"): Promise<void> {
  const id = websiteId();
  if (!id) return;
  try {
    const h = await headers();
    await fetch(`${UMAMI_URL}/api/send`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "User-Agent": h.get("user-agent") ?? "server",
        "X-Forwarded-For": h.get("x-forwarded-for") ?? "",
      },
      body: JSON.stringify({
        type: "event",
        payload: {
          website: id,
          name,
          url,
          hostname: (h.get("host") ?? "").split(":")[0],
        },
      }),
      signal: AbortSignal.timeout(1500),
    });
  } catch {
    // ignore: umami down / timeout — the user flow goes on
  }
}
