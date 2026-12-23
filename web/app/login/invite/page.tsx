"use client";

// #3225 — the page an invite link opens: /login/invite#<token>. The token
// is in the URL fragment, which the browser never sends to a server, so no
// access log records it. It is posted in the request body on submit.

import { useActionState, useSyncExternalStore } from "react";

import { ForgetPreviousSession } from "@/components/auth/forget-previous-session";
import { ThemeAwareLogo } from "@/components/shell/theme-aware-logo";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { PASSWORD_MAX, PASSWORD_MIN, PASSWORD_RULES } from "@/lib/invites";

import { acceptInvite } from "../actions";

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

export default function AcceptInvitePage() {
  const token = useSyncExternalStore(
    subscribe,
    () => takenToken,
    () => "",
  );
  const [state, action, pending] = useActionState(acceptInvite, {
    error: "",
  });
  const describedBy = state.error
    ? "invite-rules invite-error"
    : "invite-rules";

  return (
    <div className="flex min-h-screen items-center justify-center bg-muted/30 p-4">
      <ForgetPreviousSession />
      <div className="w-full max-w-md space-y-4">
        <div className="flex justify-center pb-2">
          <ThemeAwareLogo
            width={64}
            height={64}
            className="h-16 w-16"
            alt="security-atlas"
          />
        </div>
        <Card>
          <CardHeader>
            <CardTitle>Accept your invite</CardTitle>
            <CardDescription id="invite-rules">
              Choose a password. It {PASSWORD_RULES}.
            </CardDescription>
          </CardHeader>
          <CardContent>
            {state.error ? (
              <Alert
                variant="destructive"
                className="mb-4"
                id="invite-error"
                aria-live="polite"
              >
                <AlertDescription>{state.error}</AlertDescription>
              </Alert>
            ) : null}
            <form action={action} className="space-y-4">
              <input type="hidden" name="token" value={token} />
              <div className="space-y-2">
                <label htmlFor="password" className="text-sm font-medium">
                  New password
                </label>
                <Input
                  id="password"
                  name="password"
                  type="password"
                  required
                  minLength={PASSWORD_MIN}
                  maxLength={PASSWORD_MAX}
                  autoComplete="new-password"
                  aria-describedby={describedBy}
                />
              </div>
              <div className="space-y-2">
                <label htmlFor="confirm" className="text-sm font-medium">
                  Confirm password
                </label>
                <Input
                  id="confirm"
                  name="confirm"
                  type="password"
                  required
                  autoComplete="new-password"
                  aria-describedby={describedBy}
                />
              </div>
              <Button type="submit" className="w-full" disabled={pending}>
                Set password and sign in
              </Button>
            </form>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
