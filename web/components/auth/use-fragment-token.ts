"use client";

// The token of a one-time link (/login/invite#<token>, /login/reset#<token>).
// The browser never sends the fragment to a server, so no access log records
// it.

import { useSyncExternalStore } from "react";

// The token read from the address bar. It is taken out of the URL at once, so
// a link left unfinished does not sit in the bar or the browser history.
let takenToken = "";

function subscribe(onChange: () => void): () => void {
  const take = () => {
    const hash = window.location.hash.slice(1);
    if (!hash) return;
    takenToken = hash;
    window.history.replaceState(null, "", window.location.pathname);
    onChange();
  };
  take();
  window.addEventListener("hashchange", take);
  return () => window.removeEventListener("hashchange", take);
}

export function useFragmentToken(): string {
  return useSyncExternalStore(
    subscribe,
    () => takenToken,
    () => "",
  );
}
