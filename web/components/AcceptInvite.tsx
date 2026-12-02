"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { acceptInviteAction } from "@/app/actions";
import { ResendVerifyControl } from "@/components/ResendVerifyControl";

// The API refuses an unverified invitee (internal/api/members_rpc.go). A new
// signup that arrived through this invite is exactly that person, and the raw
// lowercase API sentence used to be the whole answer (review I2). The verify
// link lands on /dashboard, so the way back here is this same invite link.
const VERIFY_FIRST = "Verify your email first, then open this invite link again.";

export function AcceptInvite({ token }: { token: string }) {
  const [error, setError] = useState("");
  const [accepted, setAccepted] = useState(false);
  const [pending, start] = useTransition();
  const router = useRouter();

  function handleAccept() {
    setError("");
    start(async () => {
      const r = await acceptInviteAction(token);
      if (r.error) {
        setError(/verify your email/i.test(r.error) ? VERIFY_FIRST : r.error);
      } else {
        setAccepted(true);
        router.push("/dashboard");
      }
    });
  }

  if (accepted) {
    return (
      <p className="mono fs-md" style={{ color: "var(--grass-bright)" }}>
        Invite accepted. Redirecting to your dashboard…
      </p>
    );
  }

  return (
    <div>
      <button
        className="btn btn-primary"
        onClick={handleAccept}
        disabled={pending}
      >
        {pending ? "Accepting…" : "Accept invite"}
      </button>
      {error && (
        <p
          role="alert" className="mono fs-sm"
          style={{ marginTop: 14, color: "var(--bad)" }}>
          {error}
        </p>
      )}
      {error === VERIFY_FIRST ? <div style={{ marginTop: 10 }}><ResendVerifyControl /></div> : null}
    </div>
  );
}
