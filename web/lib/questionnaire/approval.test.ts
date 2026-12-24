import { describe, expect, it } from "vitest";

import { answerApproval } from "./approval";
import { approveRequestBody } from "./review-queue";

describe("answerApproval", () => {
  it("has no approval state for a manual or missing answer", () => {
    expect(answerApproval(undefined)).toBeNull();
    expect(answerApproval({ ai_assisted: false })).toBeNull();
  });

  it("tells an approved answer from one needing approval", () => {
    expect(answerApproval({ ai_assisted: true, human_approved: true })).toBe(
      "approved",
    );
    expect(answerApproval({ ai_assisted: true, human_approved: false })).toBe(
      "needed",
    );
  });
});

describe("approveRequestBody", () => {
  it("keeps the answer value the reviewer was shown", () => {
    expect(approveRequestBody("a-1", "text", "yes").answer_value).toBe("yes");
  });
});

it("sends back the hash of the draft that was shown", () => {
  expect(approveRequestBody("a-1", "text", "yes", "h-1").content_hash).toBe(
    "h-1",
  );
});
