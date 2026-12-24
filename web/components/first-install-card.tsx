"use client";

// Slice 123 — first-install guidance card (client island).
//
// Lifted from web/app/login/page.tsx (slice 073) so the install-state
// read can happen in the BROWSER rather than at server-render time.
// #3375: it names the seeded account and `users reset-password`. It used
// to point at the bootstrap token, which the API refuses at /login.
//
// Why client-side: Playwright's `page.route()` only intercepts the
// browser's network traffic. The slice-073 first-time-login.spec.ts
// mocks `**/v1/install-state` expecting to drive the UI deterministically
// — but the slice-073 implementation fetched from the Server Component,
// so the mock never fired and the spec timed out under a real-atlas
// response. Moving the decision to a client island with a BFF fetch
// (`/api/install-state`) lets the mock work.
//
// Anti-criterion P0-A5 (slice 073) preserved: the sign-in form renders
// unconditionally on the parent page; this island only adds the optional
// guidance card above it. A fetch failure leaves the
// guidance card hidden — sign-in never blocks on metadata.

import { useEffect, useState } from "react";

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";

type InstallState = { first_install?: boolean };

export function FirstInstallCard() {
  const [firstInstall, setFirstInstall] = useState(false);

  useEffect(() => {
    let cancelled = false;
    fetch("/api/install-state", { cache: "no-store" })
      .then((res) => (res.ok ? (res.json() as Promise<InstallState>) : null))
      .then((body) => {
        if (cancelled) return;
        setFirstInstall(body?.first_install === true);
      })
      .catch(() => {
        // P0-A5: a metadata failure never blocks the production sign-in
        // path. Leave the card hidden.
      });
    return () => {
      cancelled = true;
    };
  }, []);

  if (!firstInstall) return null;

  return (
    <Card data-testid="first-install-card">
      <CardHeader>
        <CardTitle>First time signing in?</CardTitle>
        <CardDescription>
          Use the email and password the install was set up with:{" "}
          <code>ATLAS_DEFAULT_USER_EMAIL</code> and{" "}
          <code>ATLAS_DEFAULT_USER_PASSWORD</code>.
        </CardDescription>
      </CardHeader>
      <CardContent>
        <ul className="space-y-2 text-sm">
          <li>
            <strong>docker-compose:</strong> both are in your <code>.env</code>{" "}
            file.
          </li>
          <li>
            <strong>Helm:</strong> the password is in the chart&apos;s Secret,
            or in yours if you set <code>secrets.existingSecret</code>.
          </li>
          <li>
            <strong>Locked out of a local account?</strong> On the server, run{" "}
            <code className="rounded bg-muted px-1 py-0.5">
              atlas-cli users reset-password --email &lt;your email&gt;
            </code>{" "}
            (from release 3.0.0). A bootstrap token or recovery key does not
            sign in here.
          </li>
        </ul>
        <p className="mt-3 text-xs text-muted-foreground">
          For the full commands, see{" "}
          <a
            href="https://mgoodric.github.io/security-atlas/troubleshooting/first-login/"
            className="underline underline-offset-2"
          >
            Troubleshooting &rarr; First-time login
          </a>
          .
        </p>
      </CardContent>
    </Card>
  );
}
