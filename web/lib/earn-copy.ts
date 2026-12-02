// Guard for the Earn page copy. The honesty invariant is not a style
// preference here: the program has hard monthly caps and no measured review
// SLA, so copy that implies an absent or unbounded limit, promises a
// turnaround, or labels the program with an unearned epithet would be a
// claim we cannot back. Called from the page's own unit test.
//
// This is a literal-string net, not a semantic one (fix round 1, Task 10
// review) — it catches the obvious synonyms, not every possible phrasing.
// Widening it once already caught a self-inflicted violation: a doc comment
// on the guarded page that *described* a forbidden phrase by quoting it
// verbatim. Describe what the guard rejects; don't quote the phrases.
const FORBIDDEN = [
  /\bfree\s+hosting\s+forever\b/i,
  /\bunlimited\b/i,
  /\bwithin\s+\d+\s*(hours?|days?)\b/i,
  /\bhonest\b/i,
  /\b(forever|for\s+life|no\s+limit|uncapped|limitless)\b/i,
];

export function earnCopyGuard(copy: string): true {
  for (const re of FORBIDDEN) {
    if (re.test(copy)) throw new Error(`Earn copy makes an unbacked claim: ${re}`);
  }
  return true;
}
