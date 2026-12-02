import { draftFields, type Draft } from "@/lib/serverDraft";

// The one place a create-server draft becomes form fields (spec 2026-09-22 §4.2).
// Visible controls in both views carry no `name`, so what is submitted is
// exactly draftFields(draft) — Classic and Guided cannot drift apart.
export function DraftHiddenInputs({ draft }: { draft: Draft }) {
  return (
    <>
      {draftFields(draft).map(([name, value]) => <input key={name} type="hidden" name={name} value={value} />)}
    </>
  );
}
