import Link from "next/link";
import { SectionCard } from "@/components/ui";

// The Earn-credits entry point on the wallet page.
//
// It lives in its own file so its copy can be guarded the way /earn's is:
// by RENDERING it and running earnCopyGuard over the text a customer actually
// reads. The guard is a literal-string net that (correctly) rejects words like
// "honest" and "forever", and pointing it at a whole page's SOURCE made it
// read comments as copy — it has already forced two accurate comments on
// wallet/page.tsx to be reworded to appease a test about copy they are not.
// See test/earn.test.ts for the render-based check.
export function EarnCreditsCard() {
  return (
    <SectionCard
      title="Earn credits"
      sub="Get credited for a post, video, or modpack about running a server here. A person reviews each submission."
    >
      <Link href="/dashboard/earn" className="btn">Submit for review</Link>
    </SectionCard>
  );
}
