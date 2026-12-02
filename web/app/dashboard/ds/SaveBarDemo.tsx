"use client";
import { useState } from "react";
import { SaveBar } from "@/components/ui";

export function SaveBarDemo() {
  const [dirty, setDirty] = useState(3);
  const [saving, setSaving] = useState(false);

  async function handleSave() {
    setSaving(true);
    await new Promise((r) => setTimeout(r, 900));
    setSaving(false);
    setDirty(0);
  }

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      <div style={{ display: "flex", gap: 8 }}>
        <button
          className="btn btn-ghost"
          type="button"
          onClick={() => setDirty((n) => n + 1)}
        >
          + change
        </button>
        <button
          className="btn btn-ghost"
          type="button"
          onClick={() => setDirty(0)}
        >
          reset
        </button>
      </div>
      <SaveBar
        dirtyCount={dirty}
        saving={saving}
        onSave={handleSave}
        onDiscard={() => setDirty(0)}
      />
    </div>
  );
}
