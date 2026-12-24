// Slice 166 — null-safe rendering of api_keys.allowed_kinds.
//
// The Postgres column `api_keys.allowed_kinds` is `TEXT[] NOT NULL DEFAULT
// '{}'::text[]` so a literal NULL is impossible at the schema level. However
// pgx-go decodes an empty `'{}'::text[]` value to a Go nil `[]string`, and Go's
// `encoding/json` marshals a nil slice as `null` (not `[]`). So
// `GET /api/admin/credentials` legitimately returns
// `"allowed_kinds": null` for any row whose stored array is empty — which is
// the default state of every newly-issued admin credential.
//
// The TypeScript type declares `allowed_kinds: string[]` (slice doc P0-A4:
// the wire shape semantics are unchanged — null and `[]` both mean "any
// kind"; null is a bug-shaped artifact of the encoder chain, not a separate
// semantic). Rather than propagate the lie into the type, we coerce on
// READ at the single render site.
//
// `kindsLabel` returns either "any" (the empty / nil-equivalent case) or the
// comma-joined list. Callers render the literal string "any" with a muted
// style; everything else renders as a plain join. The two-branch render
// would otherwise have to null-guard twice (length deref + join deref), so
// collapsing it into one pure helper removes both crash sites at once.

/** Sentinel returned for the empty-or-nil case. The credentials table renders
 *  this string with a muted style to indicate "no restriction" — the same
 *  semantics the backend's nil-or-empty array carries.
 */
export const ALLOWED_KINDS_ANY = "any";

/** Pure renderer: returns "any" for null/undefined/empty input; otherwise
 *  the comma-joined list. No throw, no exception path, no side effects.
 *  The caller decides the styling — this helper only decides the text.
 */
export function kindsLabel(kinds: string[] | null | undefined): string {
  if (!kinds || kinds.length === 0) {
    return ALLOWED_KINDS_ANY;
  }
  return kinds.join(", ");
}

/** Returns true when the helper should render the "any" sentinel — useful for
 *  callers that want to apply a different styling to the sentinel case (e.g.,
 *  a muted span) vs the joined-list case.
 */
export function isAnyKind(kinds: string[] | null | undefined): boolean {
  return !kinds || kinds.length === 0;
}

export const CALENDAR_ROTATE_REASON =
  "A calendar feed token cannot be rotated; revoke it and subscribe to the calendar again.";

/** #3384: why Rotate is unavailable for a key, or undefined when it is not.
 *  The platform refuses to rotate a calendar feed token (#3336).
 */
export function calendarRotateReason(
  kinds: string[] | null | undefined,
): string | undefined {
  return kinds?.includes("calendar.read.v1")
    ? CALENDAR_ROTATE_REASON
    : undefined;
}

export const UNKNOWN_STOP_TIME = "an unknown time";

/** Whether a key's own expiry has passed. No expiry, or one that cannot be
 *  read, counts as not passed.
 */
export function hasExpired(
  expiresAt: string | null | undefined,
  now: Date = new Date(),
): boolean {
  return Boolean(expiresAt) && new Date(expiresAt as string) <= now;
}

/** When a rotated-out key stops working: at the end of its grace period
 *  (`retiresAt`) or at its own expiry, whichever comes first. `stopped` says
 *  whether that time has passed. The list row and the message after a rotation
 *  both use it (#3391, #3410). A date that cannot be read gives
 *  `UNKNOWN_STOP_TIME`, never a throw: the message after a rotation holds
 *  the only copy of the new key.
 */
export function rotatedKeyStop(
  retiresAt: string,
  expiresAt: string | null | undefined,
  now: Date = new Date(),
): { when: string; stopped: boolean } {
  // `|| ""`: new Date(null) is 1970, not an unreadable date.
  let at = new Date(retiresAt || "");
  if (expiresAt) {
    const expiry = new Date(expiresAt);
    // An unreadable expiry counts too: the key may stop before `retiresAt`.
    if (Number.isNaN(expiry.getTime()) || expiry < at) at = expiry;
  }
  if (Number.isNaN(at.getTime())) {
    return { when: UNKNOWN_STOP_TIME, stopped: false };
  }
  return {
    when: `${at.toISOString().slice(0, 16).replace("T", " ")} UTC`,
    stopped: at <= now,
  };
}

/** #3391: why Rotate is unavailable for a rotated-out key, or undefined when
 *  `retiresAt` is unset. The platform refuses to rotate such a key, both
 *  during its grace period and after it.
 */
export function rotatedRotateReason(
  retiresAt: string | null | undefined,
  expiresAt: string | null | undefined,
  now: Date = new Date(),
): string | undefined {
  if (!retiresAt) return undefined;
  const { when, stopped } = rotatedKeyStop(retiresAt, expiresAt, now);
  return stopped
    ? `This key was already rotated. It stopped working at ${when}.`
    : `This key was already rotated. It works until ${when}.`;
}
