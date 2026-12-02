import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { inline, AssistantPanel } from "@/components/server/AssistantPanel";
import { useAssistantAvailable } from "@/lib/assistant";

beforeEach(() => vi.restoreAllMocks());

function mockThread(status = 200, body: unknown = { events: [], budgetLeftPct: 100 }) {
  return vi.spyOn(global, "fetch").mockResolvedValue(new Response(JSON.stringify(body), { status }));
}

// Queues distinct responses for successive fetch calls — the initial thread
// GET, then whatever POST(s) a test drives (Send, New conversation, Delete
// conversation, Send to a human).
function mockFetchSequence(...responses: Response[]) {
  const fn = vi.spyOn(global, "fetch");
  for (const r of responses) fn.mockResolvedValueOnce(r);
  return fn;
}

function jsonRes(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status });
}

// Reads the shared assistant-availability store (web/lib/assistant.ts) so a
// test can assert on it without reaching into module internals.
function AvailabilityProbe({ id }: { id: string }) {
  const available = useAssistantAvailable(id);
  return <span data-testid="avail">{String(available)}</span>;
}

describe("AssistantPanel", () => {
  it("renders nothing when the assistant is not available for this account", async () => {
    mockThread(404);
    const { container } = render(<AssistantPanel serverId="srv" />);
    await waitFor(() => expect(container.querySelector("button")).toBeNull());
  });

  it("states it is an AI and what it will never do, before the first message", async () => {
    mockThread();
    render(<AssistantPanel serverId="srv" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    expect(screen.getByText(/this is an AI assistant/i)).toBeTruthy();
    expect(screen.getByText(/can't change anything on your server/i)).toBeTruthy();
    expect(screen.getByText(/sent to Anthropic/i)).toBeTruthy();
  });

  // Rendered in place, the drawer sat inside .srv-bar (sticky, z-index 30 —
  // its own stacking context): the site nav covered its header and the
  // support widget's floating button covered Send (live stand, 2026-09-24).
  it("opens the drawer as a direct child of <body>, outside the page's stacking contexts", async () => {
    mockThread();
    const { container } = render(<div style={{ position: "sticky", zIndex: 30 }}><AssistantPanel serverId="srv-portal" /></div>);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    const drawer = screen.getByRole("complementary", { name: /server assistant/i });
    expect(drawer.parentElement).toBe(document.body);
    expect(container.contains(drawer)).toBe(false);
  });

  it("shows a support reply as its own bubble, marked as TrueTick support", async () => {
    mockThread(200, {
      budgetLeftPct: 90,
      events: [{ type: "user", text: "why lag" }, { type: "text", text: "TPS was 20." }, { type: "support", text: "Remove the duplicate PuzzlesLib." }],
    });
    render(<AssistantPanel serverId="srv-support" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    const reply = await screen.findByText("Remove the duplicate PuzzlesLib.");
    expect(reply.parentElement?.textContent).toMatch(/^TrueTick support/);
  });

  it("promises a reply in the assistant and by email once sent to a human", async () => {
    mockFetchSequence(
      jsonRes({ events: [{ type: "user", text: "why lag" }], budgetLeftPct: 100 }),
      new Response(null, { status: 204 }),
    );
    render(<AssistantPanel serverId="srv-escalate" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    fireEvent.click(screen.getByRole("button", { name: /send to a human/i }));
    expect(await screen.findByText(/sent\. we'll reply by email, and here while this conversation is open/i)).toBeInTheDocument();
  });

  it("says what it can change when writes are on", async () => {
    mockThread(200, { events: [], budgetLeftPct: 100, writes: true, actions: [] });
    render(<AssistantPanel serverId="srv-writes" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    expect(screen.getByText(/when you ask, it can change this server/i)).toBeTruthy();
    expect(screen.getByText(/undo restores settings, files and ports, not the world/i)).toBeTruthy();
    expect(screen.getByText(/other than console commands, start, stop and restart/i)).toBeTruthy();
    expect(screen.getByText(/a console command runs only after you read it and click apply/i)).toBeTruthy();
    expect(screen.queryByText(/can't change anything/i)).toBeNull();
  });

  it("shows a pending change as a card and sends Apply with its id", async () => {
    const thread = {
      budgetLeftPct: 90, writes: true,
      events: [
        { type: "user", text: "turn off online mode" },
        { type: "action", actionId: "a1", turnId: "t1", tool: "set_properties", status: "pending", text: "Change 1 server setting(s)", diff: "online-mode: true → false", reason: "it changes security settings (online-mode)" },
      ],
      actions: [{ id: "a1", turnId: "t1", tool: "set_properties", status: "pending", summary: "Change 1 server setting(s)", diff: "online-mode: true → false", reason: "it changes security settings (online-mode)", undoable: false, expiresAt: "2026-09-25T00:00:00Z" }],
    };
    const fetchMock = mockFetchSequence(jsonRes(thread), jsonRes({}), jsonRes({ ...thread, actions: [{ ...thread.actions[0], status: "applied", undoable: true, result: "Saved." }] }));
    render(<AssistantPanel serverId="srv-apply" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    expect(screen.getByText(/waiting for your ok: it changes security settings/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /undo turn/i })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^apply$/i }));
    await waitFor(() => expect(screen.getByRole("button", { name: /undo turn/i })).toBeTruthy());
    const [, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(JSON.parse(String(init.body))).toEqual({ action: "apply", actionId: "a1", decision: "apply" });
    expect(screen.queryByRole("button", { name: /^apply$/i })).toBeNull();
  });

  it("keeps Undo reachable for changes from an earlier conversation", async () => {
    const thread = {
      budgetLeftPct: 90, writes: true, events: [], actions: [],
      recent: [{ id: "old", turnId: "t-old", tool: "set_motd", status: "applied", summary: "Change the MOTD", diff: "", undoable: true, expiresAt: "2026-10-01T00:00:00Z" }],
    };
    const fetchMock = mockFetchSequence(jsonRes(thread), jsonRes({ results: [] }), jsonRes({ ...thread, recent: [] }));
    render(<AssistantPanel serverId="srv-recent" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    expect(screen.getByText(/earlier changes you can still undo/i)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /^undo$/i }));
    await waitFor(() => expect(screen.queryByText(/earlier changes you can still undo/i)).toBeNull());
    const [, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(JSON.parse(String(init.body))).toEqual({ action: "undo", turnId: "t-old" });
  });

  it("offers Undo turn and sends the turn id", async () => {
    const thread = {
      budgetLeftPct: 90, writes: true,
      events: [
        { type: "user", text: "lower view distance" },
        { type: "action", actionId: "a2", turnId: "t9", tool: "set_properties", status: "applied", text: "Change 1 server setting(s)", diff: "view-distance: 10 → 6" },
      ],
      actions: [{ id: "a2", turnId: "t9", tool: "set_properties", status: "applied", summary: "Change 1 server setting(s)", diff: "view-distance: 10 → 6", result: "Saved.", undoable: true, expiresAt: "2026-10-01T00:00:00Z" }],
    };
    const fetchMock = mockFetchSequence(jsonRes(thread), jsonRes({ results: [] }), jsonRes({ ...thread, actions: [{ ...thread.actions[0], status: "undone", undoable: false, result: "Settings restored." }] }));
    render(<AssistantPanel serverId="srv-undo" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    fireEvent.click(screen.getByRole("button", { name: /undo turn/i }));
    await waitFor(() => expect(screen.getByText(/undone\. settings restored/i)).toBeTruthy());
    const [, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(JSON.parse(String(init.body))).toEqual({ action: "undo", turnId: "t9" });
    expect(screen.queryByRole("button", { name: /undo turn/i })).toBeNull();
  });

  it("shows raw tool output under 'Measured by' and flags untraced numbers", async () => {
    mockThread(200, {
      budgetLeftPct: 80,
      events: [
        { type: "user", text: "why lag" },
        { type: "tool_call", tool: "run_diagnostic", callId: "c1" },
        { type: "tool_result", tool: "run_diagnostic", callId: "c1", result: '{"throttledPct":1.2}' },
        { type: "text", text: "Throttling 1.2% and TPS 13.5." },
        { type: "done", untracedNumbers: ["13.5"] },
      ],
    });
    render(<AssistantPanel serverId="srv" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    fireEvent.click(await screen.findByText(/measured by/i));
    expect(screen.getByText('{"throttledPct":1.2}')).toBeTruthy();
    expect(screen.getByText(/13\.5 was not found in any measurement/i)).toBeTruthy();
    expect(screen.getByText(/80% of this month's assistant budget left/i)).toBeTruthy();
  });

  // ── Review r1, Important 1: a dropped SSE stream must not brick Send ──────
  it("recovers Send after the stream drops mid-turn instead of leaving it stuck on 'Working…'", async () => {
    // First chunk arrives normally; the NEXT read on the stream errors —
    // simulating a dropped connection partway through a (up-to-240s) turn.
    const dropBody = new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode('data: {"type":"text","text":"partial"}\n\n'));
      },
      pull(controller) {
        controller.error(new Error("network drop"));
      },
    });
    mockFetchSequence(
      jsonRes({ events: [], budgetLeftPct: 100 }),
      new Response(dropBody, { status: 200 }),
    );
    render(<AssistantPanel serverId="srv-drop" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    fireEvent.change(screen.getByPlaceholderText(/why is my server lagging/i), { target: { value: "why lag" } });
    fireEvent.click(screen.getByRole("button", { name: /^send$/i }));

    // The partial reply and the connection-lost note both render...
    await waitFor(() => expect(screen.getByText("partial")).toBeTruthy());
    await waitFor(() => expect(screen.getByText(/connection lost\. try again/i)).toBeTruthy());
    // ...and Send is usable again (not stuck disabled/"Working…" for the rest
    // of the session) — typing re-enables the submit button.
    expect(screen.getByRole("button", { name: /^send$/i })).toBeTruthy();
    fireEvent.change(screen.getByPlaceholderText(/why is my server lagging/i), { target: { value: "retry" } });
    expect(screen.getByRole("button", { name: /^send$/i })).not.toBeDisabled();
  });

  // ── Review r1, Important 2: shared availability store ──────────────────────
  it("marks the shared availability store true on a 200 thread", async () => {
    mockThread(200, { events: [], budgetLeftPct: 100 });
    render(
      <>
        <AssistantPanel serverId="srv-avail-ok" />
        <AvailabilityProbe id="srv-avail-ok" />
      </>,
    );
    await waitFor(() => expect(screen.getByTestId("avail").textContent).toBe("true"));
  });

  it("does not mark the shared availability store true on a 404 thread", async () => {
    mockThread(404);
    render(
      <>
        <AssistantPanel serverId="srv-avail-404" />
        <AvailabilityProbe id="srv-avail-404" />
      </>,
    );
    // Wait for the panel's own GET to resolve (its launch button never
    // appears on a 404) before asserting the store stayed false.
    await waitFor(() => expect(screen.queryByRole("button", { name: /ask about this server/i })).toBeNull());
    expect(screen.getByTestId("avail").textContent).toBe("false");
  });

  // ── Review r1, Important 3: carried 409/400/503 handling, now tested ──────
  it("keeps the transcript and shows the curated message when delete returns a busy 409", async () => {
    mockFetchSequence(
      jsonRes({
        budgetLeftPct: 100,
        events: [{ type: "user", text: "why lag" }, { type: "text", text: "Because X." }],
      }),
      new Response("a reply is already being written — wait for it to finish", { status: 409 }),
    );
    render(<AssistantPanel serverId="srv-del-409" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));
    expect(screen.getByText("why lag")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /delete conversation/i }));
    await waitFor(() => expect(screen.getByText(/a reply is already being written/i)).toBeTruthy());
    // The transcript is untouched — a failed delete must not have cleared it.
    expect(screen.getByText("why lag")).toBeTruthy();
    expect(screen.getByText("Because X.")).toBeTruthy();
  });

  it("keeps the transcript and shows the curated message when new conversation returns a busy 409", async () => {
    mockFetchSequence(
      jsonRes({
        budgetLeftPct: 100,
        events: [{ type: "user", text: "why lag" }, { type: "text", text: "Because X." }],
      }),
      new Response("a reply is already being written — wait for it to finish", { status: 409 }),
    );
    render(<AssistantPanel serverId="srv-new-409" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));

    fireEvent.click(screen.getByRole("button", { name: /new conversation/i }));
    await waitFor(() => expect(screen.getByText(/a reply is already being written/i)).toBeTruthy());
    expect(screen.getByText("why lag")).toBeTruthy();
  });

  it("never shows 'Sent' and shows the curated message on a 400 escalate (no conversation yet)", async () => {
    mockFetchSequence(
      jsonRes({ events: [], budgetLeftPct: 100 }),
      new Response("nothing to send yet — ask the assistant something first", { status: 400 }),
    );
    render(<AssistantPanel serverId="srv-esc-400" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));

    fireEvent.click(screen.getByRole("button", { name: /send to a human/i }));
    await waitFor(() => expect(screen.getByText(/nothing to send yet/i)).toBeTruthy());
    expect(screen.queryByText(/sent\. we'll reply/i)).not.toBeInTheDocument();
  });

  it("never shows 'Sent' and shows the curated message on a 503 escalate (email send failed)", async () => {
    mockFetchSequence(
      jsonRes({ events: [], budgetLeftPct: 100 }),
      new Response("couldn't send that to support — try again in a moment", { status: 503 }),
    );
    render(<AssistantPanel serverId="srv-esc-503" />);
    fireEvent.click(await screen.findByRole("button", { name: /ask about this server/i }));

    fireEvent.click(screen.getByRole("button", { name: /send to a human/i }));
    await waitFor(() => expect(screen.getByText(/couldn't send that to support/i)).toBeTruthy());
    expect(screen.queryByText(/sent\. we'll reply/i)).not.toBeInTheDocument();
  });
});

describe("inline", () => {
  it("renders bold and code as elements and never HTML", () => {
    const { container } = render(<p>{inline("a **b** `c` <img src=x onerror=alert(1)>")}</p>);
    expect(container.querySelector("strong")?.textContent).toBe("b");
    expect(container.querySelector("code")?.textContent).toBe("c");
    expect(container.querySelector("img")).toBeNull();
  });
});
