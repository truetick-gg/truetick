import Link from "next/link";
import { notFound } from "next/navigation";
import { requireStaff } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { adminGetAssistantThread, ApiError, type AdminAssistantThread } from "@/lib/api";
import type { AssistantEvent } from "@/lib/assistant";
import { SectionCard } from "@/components/ui";
import { SupportReplyForm } from "@/components/admin/SupportReplyForm";

export const metadata = { title: "Admin · Assistant thread" };

const bubble = { margin: 0, padding: "8px 10px", borderRadius: 8, whiteSpace: "pre-wrap", lineHeight: 1.5 } as const;

// Tool results are what the model read; long ones (logs, file lists) fold.
function EventRow({ e }: { e: AssistantEvent }) {
  switch (e.type) {
    case "user":
      return <p style={{ ...bubble, background: "var(--well)", alignSelf: "flex-end", maxWidth: "85%" }}>{e.text}</p>;
    case "text":
      return <p style={bubble}>{e.text}</p>;
    case "support":
      return (
        <div style={{ ...bubble, borderLeft: "3px solid var(--grass)", background: "var(--bg-2)" }}>
          <span className="fs-sm" style={{ color: "var(--text-mute)", fontWeight: 600 }}>TrueTick support</span>
          <p style={{ margin: "4px 0 0", whiteSpace: "pre-wrap" }}>{e.text}</p>
        </div>
      );
    case "tool_call":
      return <span className="mono fs-sm" style={{ color: "var(--text-mute)" }}>→ {e.tool} {e.input ? JSON.stringify(e.input) : ""}</span>;
    case "tool_result":
      return (
        <details className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
          <summary>{e.tool ?? "result"}{e.isError ? " (error)" : ""} · {(e.result ?? "").length} chars</summary>
          <pre style={{ whiteSpace: "pre-wrap", wordBreak: "break-all", maxHeight: 320, overflow: "auto" }}>{e.result}</pre>
        </details>
      );
    case "action":
      return <p className="mono fs-sm" style={{ margin: 0 }}>action {e.tool}: {e.status} {e.text ?? ""}</p>;
    case "escalation":
    case "error":
      return <p style={{ ...bubble, borderLeft: "3px solid var(--bad)", background: "var(--bg-2)" }}>{e.text || e.reason}</p>;
    default:
      return null;
  }
}

export default async function AdminAssistantThreadPage({ params }: { params: Promise<{ threadId: string }> }) {
  const s = await requireStaff();
  // Same rule as the list: the control plane serves conversations to platform
  // admins only, and only escalated ones.
  if (s.role !== "admin") notFound();
  const { threadId } = await params;
  let t: AdminAssistantThread;
  try {
    t = await adminGetAssistantThread(threadId, callerOf(s));
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) notFound();
    throw e;
  }
  return (
    <>
      <p className="fs-sm" style={{ marginBottom: 8 }}><Link href="/dashboard/admin/assistant">← All threads</Link></p>
      <h1 className="section-title" style={{ marginBottom: 20 }}>{t.serverId} · {t.ownerEmail || t.userId}</h1>
      <div className="section-stack">
        <SectionCard title={`Escalated ${t.escalatedAt.slice(0, 16).replace("T", " ")} UTC · ${t.model}`}>
          <p className="mono fs-sm" style={{ color: "var(--text-mute)", margin: "0 0 12px" }}>
            Account <Link href={`/dashboard/admin/accounts/${t.accountId}`}>{t.accountId}</Link> · thread {t.id}
            {t.solved !== null && <> · owner marked {t.solved ? "solved" : "not solved"}</>}
          </p>
          <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
            {t.events.filter((e) => e.type !== "status" && e.type !== "done").map((e, i) => <EventRow key={i} e={e} />)}
          </div>
        </SectionCard>
        <SectionCard title="Reply">
          {!t.visibleToOwner && (
            <p className="fs-sm" style={{ color: "var(--warn)", margin: "0 0 8px" }}>
              {t.closed ? "This conversation is closed." : "The owner's assistant no longer shows this conversation."} Your reply reaches them by email only.
            </p>
          )}
          <SupportReplyForm threadId={t.id} ownerEmail={t.ownerEmail} />
        </SectionCard>
      </div>
    </>
  );
}
