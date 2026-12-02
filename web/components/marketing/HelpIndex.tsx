"use client";
import { useState } from "react";
import Link from "next/link";

export type HelpIndexItem = { href: string; title: string; description: string; category: string };

// Client half of /help: the filter needs state, the page needs the filesystem.
// 15 articles fit in memory — no search index, no backend (spec: "Что осознанно
// не делаем").
export function HelpIndex({ items }: { items: HelpIndexItem[] }) {
  const [q, setQ] = useState("");
  const needle = q.trim().toLowerCase();
  const shown = needle
    ? items.filter(i => (i.title + " " + i.description).toLowerCase().includes(needle))
    : items;
  const cats = [...new Set(shown.map(i => i.category))];

  return (
    <>
      <input
        type="search"
        className="mono help-search"
        placeholder="Search help…"
        aria-label="Search help"
        value={q}
        onChange={e => setQ(e.target.value)}
      />
      {shown.length === 0 ? (
        <p className="mono" style={{ color: "var(--text-mute)" }}>No articles match “{q}”.</p>
      ) : (
        cats.map(cat => (
          <section key={cat} className="help-cat">
            <h2>{cat}</h2>
            <div className="doc-cards">
              {shown.filter(i => i.category === cat).map(i => (
                <Link key={i.href} href={i.href} className="doc-card" data-umami-event="help-index-open">
                  <h3 className="doc-card-title">{i.title}</h3>
                  <span className="doc-card-desc">{i.description}</span>
                  <span className="doc-card-more">Read →</span>
                </Link>
              ))}
            </div>
          </section>
        ))
      )}
    </>
  );
}
