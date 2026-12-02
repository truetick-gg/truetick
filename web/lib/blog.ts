import { listDocs, getDoc, type DocMeta, type Doc } from "./content";

export type PostMeta = DocMeta;
export type Post = Doc;

export function listPosts(): PostMeta[] {
  return listDocs("blog");
}

export function getPost(slug: string): Post | null {
  return getDoc("blog", slug);
}
