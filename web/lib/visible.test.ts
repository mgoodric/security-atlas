import { describe, expect, it } from "vitest";

import { visible } from "./visible";

describe("visible", () => {
  it("writes out reordering, zero-width and odd spaces", () => {
    expect(visible("a\u202Eb\u200Bc\u00A0d\r")).toBe(
      "a‹U+202E›b‹U+200B›c‹U+00A0›d‹U+000D›",
    );
  });

  it("leaves ordinary text, newlines and tabs", () => {
    expect(visible('é "x"\n\ty <b>')).toBe('é "x"\n\ty <b>');
  });
});
