"use client";
import { useState } from "react";
import { DEFAULT_FAQ, type FaqItem } from "@/lib/faq-data";

export type { FaqItem };

export function Faq({ items = DEFAULT_FAQ }: { items?: FaqItem[] }) {
  const [open, setOpen] = useState(0); // first item open
  return (
    <div className="faq">
      {items.map((it, i) => {
        const isOpen = open === i;
        return (
          <div key={i} className={"faq-item" + (isOpen ? " open" : "")}>
            <button
              className="faq-q"
              aria-expanded={isOpen}
              aria-controls={`faq-a-${i}`}
              onClick={() => setOpen(isOpen ? -1 : i)}
            >
              {it.q}
              <span className="pm" aria-hidden="true">+</span>
            </button>
            <div className="faq-a" id={`faq-a-${i}`} role="region" aria-hidden={!isOpen}>
              <div className="faq-a-in">{it.a}</div>
            </div>
          </div>
        );
      })}
    </div>
  );
}
