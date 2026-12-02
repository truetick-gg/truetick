import { requireSession } from "@/lib/session";
import { notFound } from "next/navigation";
import type { ReactNode } from "react";

export default async function MembersLayout({ children }: { children: ReactNode }) {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") notFound();
  return <>{children}</>;
}
