"use client";

// #3226 — the page a password reset link opens: /login/reset#<token>. The
// token is posted in the request body on submit.

import Link from "next/link";
import { useActionState } from "react";

import { ForgetPreviousSession } from "@/components/auth/forget-previous-session";
import { useFragmentToken } from "@/components/auth/use-fragment-token";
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

import { resetPassword } from "../actions";

export default function ResetPasswordPage() {
  const token = useFragmentToken();
  const [state, action, pending] = useActionState(resetPassword, {
    error: "",
    done: false,
  });
  const describedBy = state.error ? "reset-rules reset-error" : "reset-rules";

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
            <CardTitle>Set a new password</CardTitle>
            <CardDescription id="reset-rules">
              Choose a password. It {PASSWORD_RULES}.
            </CardDescription>
          </CardHeader>
          <CardContent>
            {state.error ? (
              <Alert
                variant="destructive"
                className="mb-4"
                id="reset-error"
                aria-live="polite"
              >
                <AlertDescription>{state.error}</AlertDescription>
              </Alert>
            ) : null}
            {state.done ? (
              <p className="text-sm" role="status">
                Your password is set and your other sessions have ended.{" "}
                <Link
                  href="/login"
                  className="text-primary underline-offset-4 hover:underline"
                >
                  Sign in
                </Link>
              </p>
            ) : null}
            <form action={action} className="space-y-4" hidden={state.done}>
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
                Set password
              </Button>
            </form>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
