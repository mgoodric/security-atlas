// #3519 — the sign-in page's way back to /oauth/authorize, for a person who
// reached it while signing in to an app through atlas.

import { safeRedirectTarget } from "@/lib/safe-redirect";

const AUTHORIZE = "/oauth/authorize?";
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// authorizeReturn is from when it is this install's own authorize request,
// else null.
export function authorizeReturn(
  from: string | string[] | undefined,
): string | null {
  if (typeof from !== "string" || !from.startsWith(AUTHORIZE)) return null;
  const target = safeRedirectTarget(from);
  return target === from ? target : null;
}

// authorizeTenant is the tenant the authorize request runs in: the one to
// sign in to.
export function authorizeTenant(back: string): string | null {
  const tenant = new URLSearchParams(back.slice(AUTHORIZE.length)).get(
    "tenant_id",
  );
  return tenant && UUID.test(tenant) ? tenant : null;
}

// inTenant is target with the organisation the sign-in form sent: tenant
// replaces the way back's, and an empty one removes it. null means the form had
// no such field. Any other target, or an unchanged value, is returned as it is.
export function inTenant(target: string, tenant: string | null): string {
  if (tenant === null || !authorizeReturn(target)) return target;
  const query = new URLSearchParams(target.slice(AUTHORIZE.length));
  if (tenant === (query.get("tenant_id") ?? "")) return target;
  if (tenant) query.set("tenant_id", tenant);
  else query.delete("tenant_id");
  return AUTHORIZE + query.toString();
}

// afterSignIn is where a sign-in action redirects to reach target. Next
// fetches a server action's redirect target on the server and follows its
// redirects, which for /oauth/authorize would request a code there and call
// the app's callback with it. So that one goes through a page that sends the
// browser itself.
export function afterSignIn(target: string): string {
  return authorizeReturn(target)
    ? `/login/continue?from=${encodeURIComponent(target)}`
    : target;
}
