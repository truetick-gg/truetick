import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { Field, FieldHint } from "@/components/ui/Field";
describe("Field", () => {
  it("renders an input with .field by default", () => { render(<Field aria-label="x" />); expect(screen.getByLabelText("x")).toHaveClass("field"); });
  it("as=select renders a select", () => { render(<Field as="select" aria-label="s"><option>a</option></Field>); expect(screen.getByLabelText("s").tagName).toBe("SELECT"); });
  it("block adds field--block", () => { render(<Field block aria-label="b" />); expect(screen.getByLabelText("b").className).toContain("field--block"); });
  it("FieldHint tone=bad adds .bad", () => { render(<FieldHint tone="bad">nope</FieldHint>); expect(screen.getByText("nope")).toHaveClass("bad"); });
});
