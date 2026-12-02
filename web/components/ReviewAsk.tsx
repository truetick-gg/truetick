"use client";
import { useEffect, useState } from "react";

const KEY = "tt-review-ask-dismissed";

// Small card asking for an honest Trustpilot review. The dashboard page gates
// rendering (TRUSTPILOT_URL set + account has servers); dismiss sticks per
// browser via localStorage.
export function ReviewAsk({ url }: { url: string }) {
  const [hidden, setHidden] = useState(true);
  useEffect(() => {
    setHidden(localStorage.getItem(KEY) === "1");
  }, []);
  if (hidden) return null;
  return (
    <div className="mono fs-sm"
      style={{
        display: "flex",
        alignItems: "center",
        gap: 12,
        flexWrap: "wrap",
        marginTop: 26,
        padding: "10px 14px",
        border: "2px solid var(--line)",
      }}>
      <span>
        Been running your server for a while? An honest review, good or bad, helps others judge us.
      </span>
      <a
        href={url}
        target="_blank"
        rel="noopener noreferrer" className="btn btn-ghost fs-sm"
        style={{ padding: "6px 12px"}}>
        Review on Trustpilot
      </a>
      <button
        type="button"
        className="btn btn-ghost"
        style={{ padding: "6px 12px", fontSize: 13 }}
        onClick={() => {
          localStorage.setItem(KEY, "1");
          setHidden(true);
        }}
      >
        Dismiss
      </button>
    </div>
  );
}
