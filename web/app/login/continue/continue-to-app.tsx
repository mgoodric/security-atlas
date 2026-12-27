"use client";

import { useEffect, useRef } from "react";

// A full navigation, not the client router: the next answer is a redirect to
// the app that is signing in. The plain link covers a browser without script.
export function ContinueToApp({ to }: { to: string }) {
  const gone = useRef(false);
  useEffect(() => {
    if (gone.current) return;
    gone.current = true;
    window.location.replace(to);
  }, [to]);

  return (
    <p className="text-sm">
      Signed in.{" "}
      <a href={to} className="underline">
        Continue to the app
      </a>
    </p>
  );
}
