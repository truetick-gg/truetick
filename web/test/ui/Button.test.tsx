import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { Button } from "@/components/ui/Button";
describe("Button", () => {
  it("default variant uses .btn", () => { render(<Button>Go</Button>); expect(screen.getByRole("button")).toHaveClass("btn"); });
  it("primary variant adds .btn-primary", () => { render(<Button variant="primary">Go</Button>); expect(screen.getByRole("button").className).toContain("btn-primary"); });
  it("danger variant adds .btn-danger", () => { render(<Button variant="danger">Del</Button>); expect(screen.getByRole("button").className).toContain("btn-danger"); });
  it("busy disables and swaps to busyLabel", () => { render(<Button busy busyLabel="Saving…">Save</Button>); const b = screen.getByRole("button"); expect(b).toBeDisabled(); expect(b).toHaveTextContent("Saving…"); });
  it("size sm adds .btn-sm, md adds neither size class", () => { render(<><Button size="sm">S</Button><Button>M</Button></>); const [s, m] = screen.getAllByRole("button"); expect(s).toHaveClass("btn-sm"); expect(m).not.toHaveClass("btn-sm"); expect(m).not.toHaveClass("btn-lg"); });
  it("merges passthrough className", () => { render(<Button className="extra">Go</Button>); expect(screen.getByRole("button")).toHaveClass("extra"); });
});
