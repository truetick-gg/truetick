"use client";
import { useState } from "react";
import { SearchBox } from "@/components/ui";

export function SearchDemo() {
  const [q, setQ] = useState("");
  return <SearchBox value={q} onChange={setQ} placeholder="Search servers…" />;
}
