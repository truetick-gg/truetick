import { describe, it, expect } from "vitest";
import { render } from "@testing-library/react";
import { IconPulse, IconBox, IconGrassBlock } from "@/components/icons/custom";
import { IconPlay, IconTrash } from "@/components/icons";
import { BrandMark } from "@/components/BrandMark";

describe("custom pixel icons", () => {
  it("renders an svg with the requested size and crisp edges", () => {
    const { container } = render(<IconPulse size={24} />);
    const svg = container.querySelector("svg")!;
    expect(svg.getAttribute("width")).toBe("24");
    expect(svg.getAttribute("height")).toBe("24");
    expect(svg.getAttribute("viewBox")).toBe("0 0 24 24");
    expect(svg.getAttribute("shape-rendering")).toBe("crispEdges");
    expect(svg.getAttribute("aria-hidden")).toBe("true");
  });

  it("defaults to size 20 and inherits color via currentColor", () => {
    const { container } = render(<IconBox />);
    const svg = container.querySelector("svg")!;
    expect(svg.getAttribute("width")).toBe("20");
    expect(svg.getAttribute("fill")).toBe("currentColor");
  });

  it("GrassBlock keeps its fixed palette (no currentColor)", () => {
    const { container } = render(<IconGrassBlock />);
    const svg = container.querySelector("svg")!;
    expect(svg.getAttribute("fill")).toBeNull();
    expect(container.querySelector('rect[fill="#7c5331"]')).not.toBeNull();
  });
});

describe("generated pixel icons", () => {
  it("renders pixelarticons paths with currentColor", () => {
    const { container } = render(<IconPlay size={16} />);
    const svg = container.querySelector("svg")!;
    expect(svg.getAttribute("width")).toBe("16");
    expect(svg.getAttribute("fill")).toBe("currentColor");
    expect(container.querySelector("path")).not.toBeNull();
    expect(svg.getAttribute("shape-rendering")).toBe("crispEdges");
    expect(svg.getAttribute("aria-hidden")).toBe("true");
  });

  it("exports the panel action set", () => {
    expect(IconTrash).toBeTypeOf("function");
  });

  it("exports the new menu/copy/chevron icons with the icon contract", async () => {
    const { IconMenu, IconCopy, IconChevronRight } = await import("@/components/icons");
    for (const Icon of [IconMenu, IconCopy, IconChevronRight]) {
      expect(Icon).toBeTypeOf("function");
      const { container } = render(<Icon size={16} />);
      const svg = container.querySelector("svg")!;
      expect(svg.getAttribute("fill")).toBe("currentColor");
      expect(svg.getAttribute("shape-rendering")).toBe("crispEdges");
      expect(container.querySelector("path")).not.toBeNull();
    }
  });
});

describe("BrandMark", () => {
  it("renders the canonical 12x12 pulse mark", () => {
    const { container } = render(<BrandMark />);
    const svg = container.querySelector("svg")!;
    expect(svg.getAttribute("viewBox")).toBe("0 0 12 12");
    expect(svg.getAttribute("width")).toBe("28");
    expect(container.querySelector('rect[fill="#8fe35c"]')).not.toBeNull();
    expect(svg.getAttribute("aria-hidden")).toBe("true");
    expect(svg.getAttribute("shape-rendering")).toBe("crispEdges");
  });

  it("supports the simplified (favicon) variant", () => {
    const { container } = render(<BrandMark simplified size={16} />);
    expect(container.querySelector("svg")!.getAttribute("width")).toBe("16");
    expect(container.querySelector('rect[fill="#25382c"]')).toBeNull();
  });
});
