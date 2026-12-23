"use client";

import { useEffect } from "react";

import { createApiLinkGuard } from "@/lib/auth/api-link-guard";

/** Checks the session before any link to `/api/*` is followed (#3302). */
export function ApiLinkGuard() {
  useEffect(() => {
    const guard = createApiLinkGuard({
      location: window.location,
      fetch: (input, init) => window.fetch(input, init),
    });
    document.addEventListener("click", guard);
    return () => document.removeEventListener("click", guard);
  }, []);
  return null;
}
