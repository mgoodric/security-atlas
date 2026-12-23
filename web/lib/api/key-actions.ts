// #3391: rotate and revoke of an API key, from the browser, with failures
// worded for the person at the page. Used by Settings, API tokens and Admin,
// API keys.

import { upstreamErrorMessage } from "./_shared";
import type { AdminCredentialRotateResponse } from "./admin";

export type KeyAction = "rotate" | "revoke";

const DONE: Record<KeyAction, string> = {
  rotate: "rotated",
  revoke: "revoked",
};

/** A 404: revoked, already rotated, or never there. The text says no more. */
export const KEY_GONE = "This key is no longer available. Reload the page.";

export function keyActionFailed(action: KeyAction): string {
  return `The server could not ${action} this key. Try again.`;
}

/** No answer arrived, so the action may or may not have happened. */
export function keyActionUnconfirmed(action: KeyAction): string {
  return `The connection failed, so this key may or may not have been ${DONE[action]}. Reload the page to check.`;
}

/** A refusal that came with no wording of its own. */
export function keyActionRefused(action: KeyAction): string {
  return `This key could not be ${DONE[action]}. Reload the page and try again.`;
}

async function postKeyAction(action: KeyAction, id: string): Promise<Response> {
  let res: Response;
  try {
    res = await fetch(
      `/api/admin/credentials/${encodeURIComponent(id)}/${action}`,
      { method: "POST" },
    );
  } catch {
    throw new Error(keyActionUnconfirmed(action));
  }
  if (res.ok) return res;
  if (res.status >= 500) throw new Error(keyActionFailed(action));
  if (res.status === 404) throw new Error(KEY_GONE);
  throw new Error(await upstreamErrorMessage(res, keyActionRefused(action)));
}

/** The successor's bearer plaintext is returned once, to the caller. */
export async function rotateKey(
  id: string,
): Promise<AdminCredentialRotateResponse> {
  const res = await postKeyAction("rotate", id);
  try {
    return (await res.json()) as AdminCredentialRotateResponse;
  } catch {
    throw new Error(keyActionUnconfirmed("rotate"));
  }
}

export async function revokeKey(id: string): Promise<void> {
  await postKeyAction("revoke", id);
}
