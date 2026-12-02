import { useSyncExternalStore } from "react";

export type AssistantEvent = {
  // "support": a reply a human from TrueTick support wrote into an escalated thread.
  type: "user" | "status" | "text" | "tool_call" | "tool_result" | "action" | "escalation" | "error" | "done" | "support";
  text?: string;
  tool?: string;
  callId?: string;
  input?: unknown;
  result?: string;
  isError?: boolean;
  reason?: "budget_exhausted" | "platform_budget_exhausted" | "refusal" | "provider_error" | "platform_unmeasured";
  budgetLeftPct?: number;
  untracedNumbers?: string[];
  // "action" events (S2): one change the assistant made or proposed. status is
  // the state when the event was written; ActionView carries the current one.
  actionId?: string;
  turnId?: string;
  status?: ActionStatus;
  diff?: string;
};

export type ActionStatus = "pending" | "applying" | "applied" | "failed" | "dismissed" | "undoing" | "undone" | "expired";

// ActionView is an action's CURRENT state from GET /thread (and from the
// apply response) — the panel overlays it on the transcript's action event.
export type ActionView = {
  id: string;
  turnId: string;
  tool: string;
  status: ActionStatus;
  summary: string;
  diff: string;
  reason?: string;
  result?: string;
  undoable: boolean;
  expiresAt: string;
};

// parseSSE splits "data: <json>\n\n" frames. A frame cut across chunks rides in
// `carry` to the next call; a frame that is not JSON is dropped, not thrown.
export function parseSSE(chunk: string, carry: string): { events: AssistantEvent[]; carry: string } {
  const buf = carry + chunk;
  const frames = buf.split("\n\n");
  const rest = frames.pop() ?? "";
  const events: AssistantEvent[] = [];
  for (const f of frames) {
    const line = f.split("\n").find((l) => l.startsWith("data: "));
    if (!line) continue;
    try {
      events.push(JSON.parse(line.slice(6)) as AssistantEvent);
    } catch {
      /* malformed frame: skip */
    }
  }
  return { events, carry: rest };
}

// streamTurn calls the panel's own assistant proxy (not the control plane
// directly — the browser never carries the service key or account/user
// headers; see app/dashboard/servers/[id]/assistant/route.ts) and yields
// parsed SSE events as they arrive.
export async function* streamTurn(serverId: string, text: string): AsyncGenerator<AssistantEvent> {
  const res = await fetch(`/dashboard/servers/${encodeURIComponent(serverId)}/assistant`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ action: "turn", text }),
  });
  if (!res.ok || !res.body) {
    yield { type: "error", text: res.status === 409 ? "A reply is already being written. Wait for it to finish." : "The assistant is unavailable right now." };
    yield { type: "done" };
    return;
  }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let carry = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    const r = parseSSE(dec.decode(value, { stream: true }), carry);
    carry = r.carry;
    for (const e of r.events) yield e;
  }
}

// Whether the assistant is available for THIS account on THIS server —
// AssistantPanel learns this from its own thread GET (404 = not in the
// beta / not a member, an expected S1 case) and is the only writer.
// DiagnosticsPanel has no thread of its own to ask, so its "Explain this"
// button (which only opens AssistantPanel's drawer, never fetches anything
// itself) reads this shared store instead of guessing — otherwise it would
// render a button that opens a drawer AssistantPanel has already decided not
// to show, and the click would silently do nothing.
const assistantAvailability = new Map<string, boolean>();
const assistantAvailabilityListeners = new Set<() => void>();

export function setAssistantAvailable(serverId: string, available: boolean): void {
  if (assistantAvailability.get(serverId) === available) return;
  assistantAvailability.set(serverId, available);
  for (const listener of assistantAvailabilityListeners) listener();
}

export function useAssistantAvailable(serverId: string): boolean {
  return useSyncExternalStore(
    (onStoreChange) => {
      assistantAvailabilityListeners.add(onStoreChange);
      return () => assistantAvailabilityListeners.delete(onStoreChange);
    },
    () => assistantAvailability.get(serverId) ?? false,
    // Server snapshot: this store only ever reflects a client-side fetch
    // result, so there is nothing to know during SSR — false, same as the
    // unset default above.
    () => false,
  );
}
