// #3229 — model output shown to a person deciding on it: a character that
// cannot be seen, or that reorders the text around it, is written out as
// ‹U+XXXX›. Newlines and tabs stay. The platform does the same to a
// proposal's review; this covers the strings shown beside it.

const HIDDEN =
  /[^\S ]|[\p{Cc}\p{Cf}\p{Default_Ignorable_Code_Point}\p{Variation_Selector}\u2800]/gu;

export function visible(s: string): string {
  return s.replace(HIDDEN, (c) =>
    c === "\n" || c === "\t"
      ? c
      : `‹U+${c.codePointAt(0)!.toString(16).toUpperCase().padStart(4, "0")}›`,
  );
}
