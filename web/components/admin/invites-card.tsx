"use client";

// #3225 — Admin › Users: invite a person with a link and a local password,
// list open invites, cancel or reissue them, and turn invites off for an
// organisation that requires SSO. The platform is the authority on every
// action; this card shows its refusals.

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { RoleBadge, ROLES, type Role } from "@/components/admin/roles";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Timestamp } from "@/components/ui/timestamp";
import { upstreamErrorMessage } from "@/lib/api/_shared";
import { inviteLink, type InviteList, type IssuedInvite } from "@/lib/invites";

const BASE = "/api/admin/users/invites";

const UNUSABLE = {
  sender_not_admin:
    "Link no longer works: the sender stopped being an admin. Reissue it for a new link.",
  account_exists:
    "Link no longer works: an account with this email exists. Cancel the invite.",
};

async function send(
  path: string,
  method: string,
  body?: unknown,
): Promise<Response> {
  const res = await fetch(path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) throw new Error(await upstreamErrorMessage(res));
  return res;
}

export function InvitesCard() {
  const queryClient = useQueryClient();
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  const [sendEmail, setSendEmail] = useState(false);
  const [issued, setIssued] = useState<IssuedInvite | null>(null);
  const [copyNote, setCopyNote] = useState<"" | "copied" | "manual">("");
  // Whether the shown link was also meant to be emailed, as of the request:
  // the checkbox can change while the link is on screen.
  const [emailAsked, setEmailAsked] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const { data, error: loadError } = useQuery({
    queryKey: ["admin", "invites"],
    queryFn: async (): Promise<InviteList> =>
      (await (await send(BASE, "GET")).json()) as InviteList,
  });
  const enabled = data?.enabled ?? false;

  const mutation = useMutation({
    mutationFn: async (run: () => Promise<IssuedInvite | null>) => run(),
    onMutate: () => {
      setError(null);
      setIssued(null);
      setCopyNote("");
    },
    onSuccess: (out) => setIssued(out),
    onError: (err: Error) => setError(err.message),
    onSettled: () =>
      queryClient.invalidateQueries({ queryKey: ["admin", "invites"] }),
  });

  function reissue(id: string, email: boolean) {
    mutation.mutate(async () => {
      setEmailAsked(email);
      const res = await send(`${BASE}/${id}/reissue`, "POST", {
        send_email: email,
      });
      return (await res.json()) as IssuedInvite;
    });
  }

  function create(e: React.FormEvent) {
    e.preventDefault();
    mutation.mutate(async () => {
      setEmailAsked(sendEmail);
      const res = await send(BASE, "POST", {
        display_name: name,
        email,
        role,
        send_email: sendEmail,
      });
      setName("");
      setEmail("");
      return (await res.json()) as IssuedInvite;
    });
  }

  const link = issued ? inviteLink(window.location.origin, issued.token) : "";

  return (
    <Card data-testid="invites-card">
      <CardHeader>
        <CardTitle>Invite a person</CardTitle>
        <CardDescription>
          They open a link, set a password and sign in with the role you choose.
          No identity provider is needed.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {loadError || error ? (
          <Alert variant="destructive" data-testid="invite-error">
            <AlertDescription>
              {error ?? (loadError as Error).message}
            </AlertDescription>
          </Alert>
        ) : null}

        <label className="flex items-center gap-2 text-sm">
          <Checkbox
            data-testid="invites-enabled"
            checked={enabled}
            disabled={!data || mutation.isPending}
            onCheckedChange={(v) =>
              mutation.mutate(async () => {
                await send(`${BASE}/settings`, "PUT", { enabled: v === true });
                return null;
              })
            }
          />
          Allow local invites. Turn off if your organisation requires SSO; links
          already sent stop working.
        </label>

        {enabled ? (
          <form onSubmit={create} className="flex flex-wrap items-end gap-3">
            <div className="space-y-1">
              <label htmlFor="invite-name" className="text-sm font-medium">
                Name
              </label>
              <Input
                id="invite-name"
                required
                maxLength={200}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </div>
            <div className="space-y-1">
              <label htmlFor="invite-email" className="text-sm font-medium">
                Email
              </label>
              <Input
                id="invite-email"
                type="email"
                required
                value={email}
                onChange={(e) => setEmail(e.target.value)}
              />
            </div>
            <div className="space-y-1">
              <label htmlFor="invite-role" className="text-sm font-medium">
                Role
              </label>
              <Select
                id="invite-role"
                value={role}
                onChange={(e) => setRole(e.target.value as Role)}
              >
                {ROLES.map((r) => (
                  <option key={r} value={r}>
                    {r}
                  </option>
                ))}
              </Select>
            </div>
            {data?.email_available ? (
              <label className="flex items-center gap-2 pb-2 text-sm">
                <Checkbox
                  checked={sendEmail}
                  onCheckedChange={(v) => setSendEmail(v === true)}
                />
                Also email the link
              </label>
            ) : null}
            <Button type="submit" disabled={mutation.isPending}>
              Create invite
            </Button>
          </form>
        ) : null}

        {issued ? (
          <div className="space-y-2 rounded-lg border p-3">
            <p className="text-sm">
              Link for {issued.invite.email}. Copy it now: it is not shown
              again.
              {issued.email_sent ? " It was also emailed." : ""}
              {emailAsked && !issued.email_sent
                ? " The email could not be sent."
                : ""}
            </p>
            <div className="flex gap-2">
              <Input
                readOnly
                aria-label="Invite link"
                data-testid="invite-link"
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

        {data && data.items.length > 0 ? (
          <Table data-testid="pending-invites">
            <TableHeader>
              <TableRow>
                <TableHead>Pending invite</TableHead>
                <TableHead>Role</TableHead>
                <TableHead>Invited by</TableHead>
                <TableHead>Expires</TableHead>
                <TableHead className="text-right">Actions</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {data.items.map((i) => (
                <TableRow key={i.id} data-testid={`invite-row-${i.email}`}>
                  <TableCell>
                    <div className="font-medium">{i.display_name}</div>
                    <div className="text-xs text-muted-foreground">
                      {i.email}
                    </div>
                    {i.unusable || !enabled ? (
                      <div
                        className="text-xs text-destructive"
                        data-testid="invite-unusable"
                      >
                        {i.unusable
                          ? UNUSABLE[i.unusable]
                          : "Link does not work while local invites are off."}
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <RoleBadge role={i.role as Role} />
                  </TableCell>
                  <TableCell className="text-xs">{i.invited_by}</TableCell>
                  <TableCell className="text-xs">
                    {i.expired ? "Expired " : ""}
                    <Timestamp value={i.expires_at} />
                  </TableCell>
                  <TableCell className="space-x-2 text-right">
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={
                        !enabled ||
                        mutation.isPending ||
                        i.unusable === "account_exists"
                      }
                      onClick={() => reissue(i.id, false)}
                    >
                      Reissue
                    </Button>
                    {data.email_available ? (
                      <Button
                        variant="secondary"
                        size="sm"
                        disabled={
                          !enabled ||
                          mutation.isPending ||
                          i.unusable === "account_exists"
                        }
                        onClick={() => reissue(i.id, true)}
                      >
                        Reissue and email
                      </Button>
                    ) : null}
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={mutation.isPending}
                      onClick={() =>
                        mutation.mutate(async () => {
                          await send(`${BASE}/${i.id}/cancel`, "POST");
                          return null;
                        })
                      }
                    >
                      Cancel invite
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        ) : null}
      </CardContent>
    </Card>
  );
}
