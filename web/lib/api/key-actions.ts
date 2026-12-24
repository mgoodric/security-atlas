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

/** No answer arrived, so the action may or may not have happened.
 *  `refreshed` says the list was read again since, so it shows which.
 */
export function keyActionUnconfirmed(
  action: KeyAction,
  refreshed = false,
): string {
  let text = `The connection failed, so this key may or may not have been ${DONE[action]}.`;
  if (!refreshed) text += " Reload the page to check.";
  if (action === "rotate") {
    text +=
      " If it was rotated, the new secret was not shown: rotate the new key to get one, then revoke the key whose secret was lost.";
  }
  return text;
}

/** The text a page shows for a failed action, given whether its list has
 *  been read again since the action started.
 */
export function shownKeyError(
  action: KeyAction,
  message: string,
  refreshed: boolean,
): string {
  return message === keyActionUnconfirmed(action)
    ? keyActionUnconfirmed(action, refreshed)
    : message;
}

/** Whether a failure left the outcome unknown. */
export function isUnconfirmed(action: KeyAction, message: string): boolean {
  return message === keyActionUnconfirmed(action);
}

/** Predecessor id to the listed key that replaced it. */
export function successorsById(
  keys: readonly { id: string; last4: string; rotated_from?: string | null }[],
): Map<string, { id: string; last4: string }> {
  const m = new Map<string, { id: string; last4: string }>();
  for (const k of keys) {
    if (k.rotated_from) m.set(k.rotated_from, { id: k.id, last4: k.last4 });
  }
  return m;
}

export const SESSION_ENDED = "Your session has ended. Sign in again.";

export function keyActionForbidden(action: KeyAction): string {
  return `You do not have permission to ${action} this key.`;
}

export const PLATFORM_KEY_ONLY =
  "Only a platform super-admin can rotate or revoke this key.";

export const KEY_WIDER_THAN_CALLER =
  "This key has wider access or a longer life than the one you are signed in with, so you cannot rotate it.";

// The platform's 403s. One that already says what to do is shown as written;
// a technical one is reworded; any other is a plain "not permitted".
function forbiddenText(action: KeyAction, upstream: string): string {
  if (upstream.startsWith("this key is outside what a tenant admin manages")) {
    return PLATFORM_KEY_ONLY;
  }
  if (upstream.startsWith("rotating this key would mint one wider")) {
    return KEY_WIDER_THAN_CALLER;
  }
  if (upstream.includes("cannot be rotated")) return upstream;
  if (upstream.includes("cannot rotate another user")) return upstream;
  return keyActionForbidden(action);
}

/** What an alert calls a key: its last 4, and its label when it has one. */
export function keyName(key: { last4: string; label?: string | null }): string {
  return key.label ? `${key.last4} (${key.label})` : key.last4;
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
  // A gateway that lost the platform cannot say whether the action ran.
  if (res.status === 502 || res.status === 504) {
    throw new Error(keyActionUnconfirmed(action));
  }
  if (res.status >= 500) {
    const body = (await res.json().catch(() => null)) as {
      unconfirmed?: unknown;
    } | null;
    throw new Error(
      body?.unconfirmed === true
        ? keyActionUnconfirmed(action)
        : keyActionFailed(action),
    );
  }
  if (res.status === 401) throw new Error(SESSION_ENDED);
  if (res.status === 404) throw new Error(KEY_GONE);
  const refused = keyActionRefused(action);
  const text = await upstreamErrorMessage(res, refused);
  if (res.status === 403) throw new Error(forbiddenText(action, text));
  // The two 400s name the request's parts, which the person never sees.
  if (text.startsWith("invalid ")) throw new Error(refused);
  throw new Error(text);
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
