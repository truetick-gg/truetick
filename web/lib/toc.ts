// Post-processes marked's HTML: gives every <h2> a stable slug id and collects
// them for an "On this page" TOC. String-level so we don't depend on marked's
// renderer API shape.
export type TocEntry = { id: string; text: string };

export function slugify(text: string): string {
  return text
    .toLowerCase()
    .replace(/&[a-z#0-9]+;/g, " ")
    .replace(/[^a-z0-9\s-]/g, "")
    .trim()
    .replace(/\s+/g, "-");
}

function decodeEntities(s: string): string {
  return s
    .replace(/&lt;/g, "<").replace(/&gt;/g, ">")
    .replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, "&");
}

export function injectHeadingIds(html: string): { html: string; toc: TocEntry[] } {
  const toc: TocEntry[] = [];
  const seen = new Map<string, number>();
  // Matches attribute-less <h2> only — marked's default renderer never emits attributes; revisit if marked.use(...) ever changes that.
  const out = html.replace(/<h2>([\s\S]*?)<\/h2>/g, (_m, inner: string) => {
    const raw = inner.replace(/<[^>]+>/g, "").trim();
    let id = slugify(raw) || "section";
    const n = (seen.get(id) ?? 0) + 1;
    seen.set(id, n);
    if (n > 1) id = `${id}-${n}`;
    toc.push({ id, text: decodeEntities(raw) });
    return `<h2 id="${id}">${inner}</h2>`;
  });
  return { html: out, toc };
}
