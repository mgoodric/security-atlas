// #3216 — the one place the UI decides how a control is named. The
// organisation's own control ID (`org_control_id`, from the platform's
// `control_own_id` rule) comes first and the SCF code second. A control
// with no own ID is named as it was before.

export type ControlIds = {
  org_control_id?: string | null;
  scf_id?: string | null;
};

/** The ID a control is shown by: its own, else the SCF code, else "". */
export function controlDisplayId(c: ControlIds): string {
  return c.org_control_id || c.scf_id || "";
}

/** The SCF code as secondary text, when the own ID took first place. */
export function controlSecondaryId(c: ControlIds): string {
  return c.org_control_id ? c.scf_id ?? "" : "";
}

/** "<display id> <title>", or the title alone when there is no ID. */
export function controlLabel(c: ControlIds & { title: string }): string {
  const id = controlDisplayId(c);
  return id ? `${id} ${c.title}` : c.title;
}

/**
 * "<own id> <title>", or null when the control is unknown or has no own
 * ID, so a surface keeps exactly what it showed before.
 */
export function ownControlLabel(
  c: (ControlIds & { title: string }) | null | undefined,
): string | null {
  return c?.org_control_id ? `${c.org_control_id} ${c.title}` : null;
}
