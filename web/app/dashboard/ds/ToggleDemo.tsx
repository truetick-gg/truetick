"use client";
import { useState } from "react";
import { Toggle } from "@/components/ui";

export function ToggleDemo() {
  const [on, setOn] = useState(false);
  return (
    <Toggle
      on={on}
      onChange={setOn}
      label="Auto-sleep when empty"
      sub="scale-to-zero after 5 min idle"
    />
  );
}
