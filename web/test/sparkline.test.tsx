import { describe, expect, it } from "vitest";
import { render } from "@testing-library/react";
import { Sparkline } from "@/components/Sparkline";

describe("Sparkline", () => {
  it("renders an svg polyline with non-empty points for a series", () => {
    const { container } = render(<Sparkline values={[20, 20, 18, 15]} max={20} />);
    const svg = container.querySelector("svg");
    expect(svg).toBeTruthy();
    const polyline = container.querySelector("polyline");
    expect(polyline).toBeTruthy();
    const points = polyline!.getAttribute("points") ?? "";
    expect(points.length).toBeGreaterThan(0);
    expect(points.split(" ")).toHaveLength(4);
    // Pins the y-inversion: a max-value sample sits at the TOP (y=0), not bottom.
    expect(points.split(" ")[0]).toBe("0.0,0.0");
  });

  it("renders nothing for empty values (honest empty, no fake flatline)", () => {
    const { container } = render(<Sparkline values={[]} max={20} />);
    expect(container.querySelector("svg")).toBeNull();
  });

  it("renders nothing for a single sample", () => {
    const { container } = render(<Sparkline values={[20]} max={20} />);
    expect(container.querySelector("svg")).toBeNull();
  });
});
