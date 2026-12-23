// Links to `/api/*` are native downloads and navigations, so the page never
// sees their status: with an expired session the person got a failed
// download or a page of JSON (#3302). A plain click on one asks the
// platform about the session first.

import { SIGNED_OUT_MESSAGE } from "@/lib/api/download";

type Deps = {
  location: {
    origin: string;
    pathname: string;
    search: string;
    assign(url: string): void;
  };
  fetch: (input: string, init?: RequestInit) => Promise<{ status: number }>;
};

type Link = { href: string; click(): void };

const CHECK_TIMEOUT_MS = 3000;

/**
 * Returns a document `click` listener. A 401 from `/api/me` sends the
 * person to sign in; anything else, a failed check included, follows the
 * link as it would have been. Modified clicks are left to the browser.
 */
export function createApiLinkGuard({ location, fetch }: Deps) {
  const checked = new WeakSet<Link>();
  return (event: MouseEvent): void => {
    if (event.defaultPrevented || event.button !== 0) return;
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
      return;
    const link = (event.target as Element).closest<HTMLAnchorElement>(
      "a[href]",
    ) as Link | null;
    if (!link) return;
    // The second click, made below once the session has been checked.
    if (checked.delete(link)) return;
    const url = new URL(link.href, location.origin);
    if (url.origin !== location.origin || !url.pathname.startsWith("/api/")) {
      return;
    }
    event.preventDefault();
    void fetch("/api/me", {
      cache: "no-store",
      // A check that hangs must not hold the link: it fails into the catch.
      signal: AbortSignal.timeout(CHECK_TIMEOUT_MS),
    })
      .catch(() => null)
      .then((res) => {
        if (res?.status === 401) {
          const query = new URLSearchParams({
            from: location.pathname + location.search,
            error: SIGNED_OUT_MESSAGE,
          });
          location.assign(`/login?${query}`);
          return;
        }
        checked.add(link);
        link.click();
      });
  };
}
