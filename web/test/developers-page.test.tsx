import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import Developers, { metadata } from "@/app/(marketing)/developers/page";
import sitemap from "@/app/sitemap";

describe("/developers", () => {
  it("has canonical + a developer-focused title", () => {
    expect(metadata.alternates?.canonical).toBe("/developers");
    expect(String(metadata.title)).toMatch(/developer|api|sdk|cli|mcp/i);
  });
  it("renders the dev loop snippet and all four surfaces", () => {
    render(<Developers />);
    expect(screen.getAllByText(/truetick dev/)).toHaveLength(2);
    expect(screen.getByText(/npm i @truetick\/sdk/)).toBeInTheDocument();
    expect(screen.getByText(/npx @truetick\/cli/)).toBeInTheDocument();
    expect(screen.getByText(/npx -y @truetick\/mcp/)).toBeInTheDocument();
    expect(screen.getAllByText(/x-api-key/)).toHaveLength(2);
  });
  it("is in the sitemap", () => {
    expect(sitemap().map(e => e.url)).toContain("https://truetick.gg/developers");
  });
});
