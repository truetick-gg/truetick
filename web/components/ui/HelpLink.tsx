import Link from "next/link";

// Contextual entry into the Help Center, rendered at the top of every server
// section that has an article. Deliberately quiet: it must be findable when
// someone is stuck and ignorable otherwise.
export function HelpLink({ slug, sectionId }: { slug: string; sectionId: string }) {
  return (
    <Link
      href={`/help/${slug}`}
      className="pane-help"
      target="_blank"
      rel="noopener"
      data-umami-event="help-section"
      data-umami-event-section={sectionId}
    >
      ? Help
    </Link>
  );
}
