"use client";

// #3226 — Admin › Users: issue a single-use link with which a person with a
// local password chooses a new one. The admin copies the link; they never see
// or choose the password.

import { useMutation } from "@tanstack/react-query";
import { useState } from "react";

import { MintedKeysWarning } from "@/components/admin/minted-keys-warning";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPortal,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { upstreamErrorMessage } from "@/lib/api/_shared";
import { resetLink } from "@/lib/invites";

export function PasswordResetDialog({
  userID,
  email,
  onClose,
}: {
  userID: string;
  email: string;
  onClose: () => void;
}) {
  const [copyNote, setCopyNote] = useState<"" | "copied" | "manual">("");
  const issue = useMutation({
    mutationFn: async (): Promise<string> => {
      const res = await fetch(`/api/admin/users/${userID}/password-reset`, {
        method: "POST",
      });
      if (!res.ok) throw new Error(await upstreamErrorMessage(res));
      const body = (await res.json()) as { token: string };
      return resetLink(window.location.origin, body.token);
    },
  });
  const link = issue.data ?? "";

  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogPortal>
        <DialogContent data-testid="password-reset-dialog">
          <DialogHeader>
            <DialogTitle>Reset password</DialogTitle>
            <DialogDescription>
              Create a link for {email} to choose a new password. It works once,
              expires in 24 hours and replaces any earlier reset link. Using it
              ends their signed-in sessions. Their API keys keep working: revoke
              them if the account was compromised.
            </DialogDescription>
          </DialogHeader>
          <MintedKeysWarning userId={userID} context="password-reset" />
          {issue.error ? (
            <Alert variant="destructive">
              <AlertDescription>{issue.error.message}</AlertDescription>
            </Alert>
          ) : null}
          {link ? (
            <div className="space-y-2">
              <p className="text-sm">Copy it now: it is not shown again.</p>
              <div className="flex gap-2">
                <Input
                  readOnly
                  aria-label="Reset link"
                  data-testid="reset-link"
                  value={link}
                  onFocus={(e) => e.currentTarget.select()}
                />
                <Button
                  type="button"
                  variant="secondary"
                  onClick={() => {
                    // No clipboard API over plain HTTP: say so.
                    if (!navigator.clipboard) return setCopyNote("manual");
                    navigator.clipboard.writeText(link).then(
                      () => setCopyNote("copied"),
                      () => setCopyNote("manual"),
                    );
                  }}
                >
                  {copyNote === "copied" ? "Copied" : "Copy link"}
                </Button>
              </div>
              {copyNote === "manual" ? (
                <p className="text-sm" role="status">
                  Select the link and copy it.
                </p>
              ) : null}
            </div>
          ) : null}
          <DialogFooter>
            <Button variant="ghost" onClick={onClose}>
              {link ? "Done" : "Cancel"}
            </Button>
            {link ? null : (
              <Button disabled={issue.isPending} onClick={() => issue.mutate()}>
                Create link
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </DialogPortal>
    </Dialog>
  );
}
