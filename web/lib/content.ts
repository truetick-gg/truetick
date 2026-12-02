import fs from "fs";
import path from "path";
import matter from "gray-matter";
import { marked } from "marked";
import { injectHeadingIds, type TocEntry } from "./toc";

export type Collection = "blog" | "compare" | "guides" | "help";

export type DocMeta = {
  slug: string;
  title: string;
  // Optional short <title> for SERP (≤~60 chars incl. the "— TrueTick" template).
  // Falls back to `title` (which stays the descriptive on-page H1/JSON-LD headline).
  metaTitle?: string;
  description: string;
  date: string;
  updated?: string;
  /** Compare only — the day the competitor's own pages were last re-opened
   *  and every claim about them re-checked. The breadcrumb prints this, not
   *  `updated`: editing our copy doesn't re-date claims about them.
   *  test/compare-sources.test.ts fails a page once it is over 90 days old. */
  checked?: string;
  competitor?: string;
  steps?: string[];
  related?: string[];
  /** Help Center only — index grouping. Mirrors a real panel group
   *  ("Operate" / "Backups & data" / "Configure" / "Account"), never an
   *  invented taxonomy: the index has to match what the panel shows. */
  category?: string;
  /** Help Center only — where the thing lives, e.g.
   *  "Server → Configure → Settings → Properties". This, not the screenshot,
   *  is what carries the instruction: it survives a redesign. */
  panelPath?: string;
  /** Help Center only — screenshot files under web/public/help/<slug>/,
   *  cross-checked against content/help/_shots.json by help-shots.test.ts. */
  shots?: string[];
};
export type Doc = DocMeta & { html: string; toc: TocEntry[] };

function dir(c: Collection): string {
  return path.join(process.cwd(), "content", c);
}

function files(c: Collection): string[] {
  const d = dir(c);
  if (!fs.existsSync(d)) return [];
  return fs.readdirSync(d).filter(f => f.endsWith(".md"));
}

// gray-matter parses unquoted YAML dates into Date objects — normalize to ISO yyyy-mm-dd.
function isoDate(v: unknown): string {
  return v instanceof Date ? v.toISOString().slice(0, 10) : String(v);
}

function metaOf(c: Collection, file: string): DocMeta {
  const { data } = matter(fs.readFileSync(path.join(dir(c), file), "utf8"));
  return {
    slug: (data.slug as string) ?? file.replace(/\.md$/, ""),
    title: data.title as string,
    ...(data.metaTitle ? { metaTitle: String(data.metaTitle) } : {}),
    description: data.description as string,
    date: isoDate(data.date),
    ...(data.updated ? { updated: isoDate(data.updated) } : {}),
    ...(data.checked ? { checked: isoDate(data.checked) } : {}),
    ...(data.competitor ? { competitor: String(data.competitor) } : {}),
    ...(Array.isArray(data.steps) ? { steps: (data.steps as unknown[]).map(String) } : {}),
    ...(Array.isArray(data.related) ? { related: (data.related as unknown[]).map(String) } : {}),
    ...(data.category ? { category: String(data.category) } : {}),
    ...(data.panelPath ? { panelPath: String(data.panelPath) } : {}),
    ...(Array.isArray(data.shots) ? { shots: (data.shots as unknown[]).map(String) } : {}),
  };
}

export function listDocs(c: Collection): DocMeta[] {
  return files(c).map(f => metaOf(c, f)).sort((a, b) => b.date.localeCompare(a.date));
}

export function getDoc(c: Collection, slug: string): Doc | null {
  const file = files(c).find(f => metaOf(c, f).slug === slug);
  if (!file) return null;
  const { content } = matter(fs.readFileSync(path.join(dir(c), file), "utf8"));
  const { html, toc } = injectHeadingIds(marked.parse(content) as string);
  return { ...metaOf(c, file), html, toc };
}
