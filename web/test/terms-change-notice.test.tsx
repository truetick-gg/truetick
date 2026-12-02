import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { render, screen } from "@testing-library/react";
import Terms from "@/app/(marketing)/terms/page";
import Privacy from "@/app/(marketing)/privacy/page";
import { TERMS_CHANGE_EFFECTIVE, NEW_TERMS_IDLE_REMOVAL, NEW_PRIVACY_IDLE_REMOVAL } from "@/components/marketing/TermsChangeNotice";

// Terms §8: a material change is announced on the page (and by email) at least
// 14 days before it takes effect. The removal of paid servers nobody starts for
// 60 days is announced on both pages it changes, above the text, with the day,
// the new wording itself (the email sends readers here for it), and what
// happens until the day.
describe("the idle-server removal notice", () => {
  for (const [name, Page, section, newText] of [
    ["terms", Terms, "section 5", NEW_TERMS_IDLE_REMOVAL],
    ["privacy", Privacy, "section 4", NEW_PRIVACY_IDLE_REMOVAL],
  ] as const) {
    it(`is on /${name}, before the text it changes, with the new wording`, () => {
      const { container } = render(<Page />);
      const note = screen.getByRole("note");
      expect(note).toHaveTextContent(`Changes on ${TERMS_CHANGE_EFFECTIVE}`);
      expect(note).toHaveTextContent(`From that day, ${section} will also say:`);
      expect(note).toHaveTextContent(newText);
      expect(note).toHaveTextContent(`Until ${TERMS_CHANGE_EFFECTIVE}, a stopped paid server is kept however long it stays stopped.`);
      const prose = container.querySelector(".blog-prose")!;
      expect(note.compareDocumentPosition(prose) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    });
  }

  // The words quote the reaper's own numbers and day (internal/api/idlereaper.go).
  const go = readFileSync(resolve(__dirname, "../../internal/api/idlereaper.go"), "utf8");
  const days = (name: string) => {
    const m = go.match(new RegExp(`const ${name} = (\\d+) \\* 24 \\* time\\.Hour`));
    return m ? Number(m[1]) : null;
  };

  it("quotes paidReapAfter and the warning lead", () => {
    const after = days("paidReapAfter");
    const warn = days("paidReapWarnAfter");
    expect(after).not.toBeNull();
    expect(warn).not.toBeNull();
    for (const text of [NEW_TERMS_IDLE_REMOVAL, NEW_PRIVACY_IDLE_REMOVAL]) {
      expect(text).toContain(`hasn't run for ${after} days may be deleted`);
      expect(text).toContain(`at least ${after! - warn!} days before`);
      expect(text).toContain("final backup");
    }
  });

  // announce-terms --effective names the same day (deploy.md §10a.2).
  it("names the day the reaper waits for (paidReapFrom)", () => {
    const m = go.match(/var PaidReapFrom = time\.Date\((\d+), time\.(\w+), (\d+), 0, 0, 0, 0, time\.UTC\)/);
    expect(m).not.toBeNull();
    const day = new Date(`${TERMS_CHANGE_EFFECTIVE} UTC`);
    expect(Number.isNaN(day.getTime())).toBe(false);
    expect(day.toISOString().slice(11, 19)).toBe("00:00:00");
    const month = day.toLocaleString("en-US", { month: "long", timeZone: "UTC" });
    expect(`${day.getUTCFullYear()} ${month} ${day.getUTCDate()}`).toBe(`${m![1]} ${m![2]} ${Number(m![3])}`);
  });
});
