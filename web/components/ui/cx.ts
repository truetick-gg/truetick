export type ClassArg = string | false | null | undefined;
export function cx(...parts: ClassArg[]): string {
  return parts.filter(Boolean).join(" ");
}
