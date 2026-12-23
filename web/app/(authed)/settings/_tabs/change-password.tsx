"use client";

// #3226 — change your own local password. Rendered only for an account that
// has one.

import { useMutation } from "@tanstack/react-query";
import { useState } from "react";

import { MintedKeysWarning } from "@/components/admin/minted-keys-warning";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { upstreamErrorMessage } from "@/lib/api/_shared";
import { PASSWORD_MAX, PASSWORD_MIN, PASSWORD_RULES } from "@/lib/invites";

export function ChangePasswordForm({
  userId,
  canManageKeys,
}: {
  userId: string;
  canManageKeys: boolean;
}) {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [confirm, setConfirm] = useState("");

  const change = useMutation({
    mutationFn: async () => {
      if (next !== confirm) throw new Error("the new passwords do not match");
      const res = await fetch("/api/me/password", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          current_password: current,
          new_password: next,
        }),
      });
      if (!res.ok) throw new Error(await upstreamErrorMessage(res));
    },
    onSuccess: () => {
      setCurrent("");
      setNext("");
      setConfirm("");
    },
  });

  const fields = [
    ["current-password", "Current password", current, setCurrent],
    ["new-password", "New password", next, setNext],
    ["confirm-password", "Confirm new password", confirm, setConfirm],
  ] as const;

  return (
    <div className="max-w-sm space-y-3 border-t pt-4">
      <form
        className="space-y-3"
        data-testid="settings-change-password"
        onSubmit={(e) => {
          e.preventDefault();
          change.mutate();
        }}
      >
        <h3 className="text-sm font-medium">Change password</h3>
        <p id="password-rules" className="text-xs text-muted-foreground">
          It {PASSWORD_RULES}. Changing it ends your other signed-in sessions.
          API keys keep working: if your account was compromised,{" "}
          {canManageKeys
            ? "revoke them."
            : "revoke any you created through the API (see Revoke a key in the API authentication guide), or ask an administrator."}
        </p>
        {fields.map(([id, label, value, set]) => (
          <div key={id} className="space-y-1">
            <label htmlFor={id} className="text-sm font-medium">
              {label}
            </label>
            <Input
              id={id}
              type="password"
              required
              minLength={id === "new-password" ? PASSWORD_MIN : undefined}
              maxLength={PASSWORD_MAX}
              autoComplete={
                id === "current-password" ? "current-password" : "new-password"
              }
              aria-describedby="password-rules"
              value={value}
              onChange={(e) => set(e.target.value)}
            />
          </div>
        ))}
        {change.error ? (
          <p className="text-xs text-destructive" role="alert">
            {change.error.message}
          </p>
        ) : null}
        {change.isSuccess ? (
          <p className="text-xs" role="status">
            Password changed.
          </p>
        ) : null}
        <Button type="submit" disabled={change.isPending}>
          Change password
        </Button>
      </form>
      {/* Outside the form, so its buttons can never submit it. */}
      {canManageKeys ? (
        <MintedKeysWarning userId={userId} context="own-password" />
      ) : null}
    </div>
  );
}
