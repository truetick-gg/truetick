import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { SortableTh } from "@/components/admin/SortableTh";
import { FilterChips } from "@/components/admin/FilterChips";

describe("SortableTh", () => {
  it("calls onSort with its own key when clicked", () => {
    const onSort = vi.fn();
    render(
      <table><thead><tr>
        <SortableTh label="Hostname" sortKey="hostname" activeKey="" dir="asc" onSort={onSort} />
      </tr></thead></table>,
    );
    fireEvent.click(screen.getByText("Hostname"));
    expect(onSort).toHaveBeenCalledWith("hostname");
  });

  it("shows an ascending arrow only when active and asc", () => {
    render(
      <table><thead><tr>
        <SortableTh label="Hostname" sortKey="hostname" activeKey="hostname" dir="asc" onSort={() => {}} />
      </tr></thead></table>,
    );
    expect(screen.getByText("Hostname ▲")).toBeTruthy();
  });

  it("shows a descending arrow only when active and desc", () => {
    render(
      <table><thead><tr>
        <SortableTh label="Hostname" sortKey="hostname" activeKey="hostname" dir="desc" onSort={() => {}} />
      </tr></thead></table>,
    );
    expect(screen.getByText("Hostname ▼")).toBeTruthy();
  });

  it("shows no arrow when a different column is active", () => {
    render(
      <table><thead><tr>
        <SortableTh label="Hostname" sortKey="hostname" activeKey="owner" dir="asc" onSort={() => {}} />
      </tr></thead></table>,
    );
    expect(screen.getByText("Hostname")).toBeTruthy();
    expect(screen.queryByText(/▲|▼/)).toBeNull();
  });
});

describe("FilterChips", () => {
  const options = [
    { key: "all", label: "All", count: 5 },
    { key: "problem", label: "Problem", count: 1 },
  ];

  it("renders each option with its count and reports the clicked key", () => {
    const onChange = vi.fn();
    render(<FilterChips options={options} active="all" onChange={onChange} />);
    expect(screen.getByText("All (5)")).toBeTruthy();
    expect(screen.getByText("Problem (1)")).toBeTruthy();
    fireEvent.click(screen.getByText("Problem (1)"));
    expect(onChange).toHaveBeenCalledWith("problem");
  });
});
