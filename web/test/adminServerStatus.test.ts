import { describe, it, expect } from "vitest";
import { isServerProblem, serverBucket } from "@/lib/adminServerStatus";

describe("isServerProblem", () => {
  it("flags install_failed and start_failed", () => {
    expect(isServerProblem("install_failed")).toBe(true);
    expect(isServerProblem("start_failed")).toBe(true);
  });

  it("flags hibernated with a startError", () => {
    expect(isServerProblem("hibernated", "boom")).toBe(true);
  });

  it("does not flag hibernated without a startError (routine sleep/prebake)", () => {
    expect(isServerProblem("hibernated")).toBe(false);
    expect(isServerProblem("hibernated", "")).toBe(false);
  });

  it("does not flag running/starting/stopping/installing", () => {
    expect(isServerProblem("running")).toBe(false);
    expect(isServerProblem("starting")).toBe(false);
    expect(isServerProblem("stopping")).toBe(false);
    expect(isServerProblem("installing")).toBe(false);
  });
});

describe("serverBucket", () => {
  it("buckets a failure state as problem even when the underlying state is hibernated", () => {
    expect(serverBucket("hibernated", "boom")).toBe("problem");
    expect(serverBucket("install_failed")).toBe("problem");
    expect(serverBucket("start_failed")).toBe("problem");
  });

  it("buckets plain running/hibernated", () => {
    expect(serverBucket("running")).toBe("running");
    expect(serverBucket("hibernated")).toBe("sleeping");
  });

  it("buckets transitional and unrecognized states as transitional", () => {
    expect(serverBucket("starting")).toBe("transitional");
    expect(serverBucket("stopping")).toBe("transitional");
    expect(serverBucket("installing")).toBe("transitional");
    expect(serverBucket("some_future_state")).toBe("transitional");
  });
});
