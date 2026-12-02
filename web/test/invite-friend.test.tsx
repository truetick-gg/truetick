import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { InviteFriend } from "@/components/dashboard/InviteFriend";

describe("InviteFriend", () => {
  it("renders share link and honest empty state", () => {
    render(<InviteFriend code="ABC123XY" invitedCount={0} earnedMicros={0} />);
    expect(screen.getByText(/truetick\.gg\/signup\?ref=ABC123XY/)).toBeInTheDocument();
    expect(screen.getByText(/no friends invited yet/i)).toBeInTheDocument();
  });

  it("shows earned summary when invites exist", () => {
    render(<InviteFriend code="ABC123XY" invitedCount={2} earnedMicros={6_000_000} />);
    expect(screen.getByText(/2 friends joined/i)).toBeInTheDocument();
    expect(screen.getByText(/\$6\.00 earned/)).toBeInTheDocument();
  });

  it("renders the heading with the referral terms", () => {
    render(<InviteFriend code="ABC123XY" invitedCount={0} earnedMicros={0} />);
    expect(screen.getByText(/invite a friend/i)).toBeInTheDocument();
    expect(screen.getByText(/you get \$3, they get \$1/i)).toBeInTheDocument();
  });
});
