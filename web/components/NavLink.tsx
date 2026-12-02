"use client";
import Link from "next/link";
import { usePathname } from "next/navigation";
import type { ReactNode } from "react";

// Nav link that highlights when the current route matches (exact or prefix).
export function NavLink({ href, exact = false, children, className }: {
  href: string; exact?: boolean; children: ReactNode; className?: string;
}) {
  const path = usePathname();
  const active = exact ? path === href : path === href || path.startsWith(href + "/");
  return (
    <Link href={href} className={className}
      aria-current={active ? "page" : undefined}
      style={active ? { color: "var(--grass-bright)" } : undefined}>
      {children}
    </Link>
  );
}
