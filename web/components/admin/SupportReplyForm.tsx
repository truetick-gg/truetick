"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { adminReplyAssistantAction } from "@/app/actions";
import { Button } from "@/components/ui";

// Must match supportReplyMax in internal/assistant/support_reply.go.
const MAX = 5000;

// Reply to an escalated assistant conversation: the control plane saves it
// into the thread (the owner's drawer shows it) and emails the owner a copy.
// The result line reports both outcomes as the API returned them — a failed
// email is said, never assumed sent.
export function SupportReplyForm({ threadId, ownerEmail }: { threadId: string; ownerEmail: string }) {
  const [text, setText] = useState("");
  const [pending, start] = useTransition();
  const [error, setError] = useState("");
  const [result, setResult] = useState("");
  const router = useRouter();

  function send() {
    const body = text.trim();
    if (!body) return;
    setError("");
    setResult("");
    start(async () => {
      const r = await adminReplyAssistantAction(threadId, body);
      if (r.error) {
        setError(r.error);
        return;
      }
      setText("");
      const where = r.visibleToOwner ? "Saved to the owner's assistant" : "Saved to the thread (not shown in the owner's assistant)";
      setResult(r.emailed ? `${where} and emailed to ${ownerEmail}.` : `${where}. Email NOT sent: ${r.emailError || "unknown error"}.`);
      router.refresh();
    });
  }

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
      <textarea
        className="field"
        rows={8}
        maxLength={MAX}
        value={text}
        onChange={(e) => setText(e.target.value)}
        placeholder="Write the reply in the owner's language. It goes to their assistant drawer and to their email."
        disabled={pending}
        aria-label="Support reply"
      />
      <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
        <Button disabled={pending || !text.trim()} busy={pending} busyLabel="Sending…" onClick={send}>
          Send reply
        </Button>
        <span className="fs-sm" style={{ color: "var(--text-mute)" }}>{text.length}/{MAX}</span>
      </div>
      {error && <p className="fs-sm" role="alert" style={{ color: "var(--bad)", margin: 0 }}>{error}</p>}
      {result && <p className="fs-sm" style={{ color: result.includes("NOT sent") ? "var(--warn)" : "var(--good)", margin: 0 }}>{result}</p>}
    </div>
  );
}
