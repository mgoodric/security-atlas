import { afterEach, describe, expect, it, vi } from "vitest";

import {
  approvalBlocker,
  asSentence,
  approveSection,
  citationHref,
  regenerateWarning,
  replacedEditsNote,
  withheldMessage,
  shownAsApproved,
  storedText,
  type StoredSection,
} from "./narrative-page";

const ID = "3f2c9a10-1b2d-4c3e-8f90-0123456789ab";
const OTHER = "99999999-1b2d-4c3e-8f90-0123456789ab";
const cites = [{ kind: "control" as const, id: ID }];
const text = `1. A state-of-the-art note on 2026-05-31 (${ID}).`;

describe("approvalBlocker", () => {
  it("allows text that cites only resolved records", () => {
    expect(approvalBlocker(text, cites)).toBe("");
    expect(approvalBlocker(text.toUpperCase(), cites)).toBe("");
  });
  it("blocks empty text", () => {
    expect(approvalBlocker("  \n", cites)).toMatch(/Write some text/);
  });
  it("blocks text whose citation was removed", () => {
    expect(approvalBlocker("Coverage is 84%.", cites)).toMatch(/at least one/);
  });
  it("blocks an invented id beside a real one", () => {
    expect(approvalBlocker(`${text} (${OTHER})`, cites)).toContain(OTHER);
  });
  it("blocks a mistyped id beside a real one", () => {
    for (const bad of [ID.slice(0, -1), ID.replace("9a10", "9g10")]) {
      expect(approvalBlocker(`${text} (${bad})`, cites)).toContain(bad);
    }
  });
  it("blocks everything when the section has no citations", () => {
    expect(approvalBlocker(text, [])).toContain(ID);
  });
});

describe("approval state", () => {
  const section = {
    draft: "draft",
    final_text: "final",
    human_approved: true,
  } as StoredSection;

  it("shows approved only for the approved text", () => {
    expect(storedText(section)).toBe("final");
    expect(shownAsApproved(section, "final")).toBe(true);
    expect(shownAsApproved(section, "final ")).toBe(false);
  });
  it("starts an unapproved section from its draft", () => {
    const open = { ...section, human_approved: false };
    expect(storedText(open)).toBe("draft");
    expect(shownAsApproved(open, "final")).toBe(false);
  });
});

it("links a citation to its record", () => {
  expect(citationHref(cites[0])).toBe(`/controls/${ID}`);
  expect(citationHref({ kind: "evidence", id: ID })).toBe(`/evidence/${ID}`);
});

it("offers a retry, not a manual write, for a withheld draft", () => {
  expect(
    withheldMessage(
      "The AI draft had no citations and was withheld. Write the section manually.",
      true,
    ),
  ).toBe(
    "The AI draft had no citations and was withheld. Try generating again.",
  );
  expect(
    withheldMessage(
      "Board-narrative AI is temporarily unavailable. Write the section manually or try again.",
      true,
    ),
  ).toBe(
    "Board-narrative AI is temporarily unavailable. Try generating again.",
  );
});

it("shows a server refusal as it is", () => {
  const refusal = "no program posture data to summarize for this period";
  expect(withheldMessage(refusal, false)).toBe(refusal);
});

it("warns about exactly what regenerating loses", () => {
  expect(regenerateWarning(false, false)).toBe("");
  expect(regenerateWarning(true, false)).toMatch(/removes its approval\.$/);
  expect(regenerateWarning(false, true)).toMatch(/unsaved edits\.$/);
  expect(regenerateWarning(true, true)).toMatch(/approval and discards/);
});

describe("approveSection", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("sends the hash that came with the text on screen", async () => {
    const fetchMock = vi.fn().mockResolvedValue(Response.json({}));
    vi.stubGlobal("fetch", fetchMock);
    await approveSection("rec-1", text, "hash-1");
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({
      record_id: "rec-1",
      final_text: text,
      content_hash: "hash-1",
    });
  });
});

describe("replacedEditsNote", () => {
  it("says so when a conflict replaced unsaved edits", () => {
    expect(replacedEditsNote(409, true)).toMatch(/unsaved edits were replaced/);
  });
  it("says nothing otherwise", () => {
    expect(replacedEditsNote(409, false)).toBe("");
    expect(replacedEditsNote(403, true)).toBe("");
  });
});

it("ends a message as a sentence once", () => {
  expect(asSentence("The draft was withheld")).toBe("The draft was withheld.");
  expect(asSentence("The draft was withheld.")).toBe("The draft was withheld.");
});
