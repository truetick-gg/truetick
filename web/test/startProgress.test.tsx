import { test, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { StartProgress } from "../components/StartProgress";

test("shows generating world with percent", () => {
  render(<StartProgress phase="generating_world" percent={53} startedAt={Date.now() - 90_000} />);
  expect(screen.getByText(/Generating world/i)).toBeInTheDocument();
  expect(screen.getByText(/53%/)).toBeInTheDocument();
});

test("starting fallback shows no fake bar", () => {
  render(<StartProgress phase="starting" percent={0} startedAt={Date.now()} />);
  expect(screen.getAllByText(/Starting/i).length).toBeGreaterThan(0);
  expect(screen.queryByRole("progressbar")).toBeNull();
});
