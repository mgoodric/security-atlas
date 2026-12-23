"use client";

// #3224 — connect an AI assistant: create a personal API key, copy the
// client configuration, and list or revoke your keys.
//
// The new key is held in component state only, never in the query cache,
// and is gone once dismissed.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { RowActions } from "@/components/ui/row-actions";
import { Select } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { upstreamErrorMessage } from "@/lib/api/_shared";

import {
  claudeCodeCommand,
  claudeDesktopConfig,
  SAVE_KEY_COMMAND,
} from "../assistant-config";

type AssistantKey = {
  id: string;
  label?: string;
  last4: string;
  roles: string[];
  created_at: string;
  expires_at: string;
  last_used_at?: string;
};

type AssistantKeyList = { items: AssistantKey[]; grantable_roles: string[] };

type NewKey = { bearer_token: string; expires_at: string };

const QUERY_KEY = ["settings-assistant-keys"];

const EXPIRY_DAYS = [7, 30, 90];

async function failure(res: Response, what: string): Promise<Error> {
  return new Error(await upstreamErrorMessage(res, what));
}

async function fetchKeys(): Promise<AssistantKeyList> {
  const res = await fetch("/api/me/api-keys", { cache: "no-store" });
  if (!res.ok) throw await failure(res, "list assistant keys");
  return (await res.json()) as AssistantKeyList;
}

export function AssistantsSection() {
  const qc = useQueryClient();
  const list = useQuery({ queryKey: QUERY_KEY, queryFn: fetchKeys });
  const [formOpen, setFormOpen] = useState(false);
  const [newKey, setNewKey] = useState<NewKey | null>(null);

  const revoke = useMutation({
    mutationFn: async (id: string) => {
      const res = await fetch(`/api/me/api-keys/${encodeURIComponent(id)}`, {
        method: "DELETE",
      });
      if (!res.ok) throw await failure(res, "revoke key");
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: QUERY_KEY }),
  });

  const roles = list.data?.grantable_roles ?? [];

  return (
    <Card id="assistants" data-testid="settings-section-assistants">
      <CardHeader>
        <div className="flex items-center justify-between gap-3">
          <div>
            <CardTitle>AI assistants</CardTitle>
            <CardDescription>
              Let Claude Code or Claude Desktop answer questions from your
              program. Each key acts as you, limited to the role you give it. A
              viewer key cannot list evidence, exceptions, audit periods or
              action plans.
            </CardDescription>
          </div>
          <Button
            size="sm"
            disabled={roles.length === 0}
            onClick={() => {
              setNewKey(null);
              setFormOpen(true);
            }}
            data-testid="settings-assistant-connect"
          >
            Connect an assistant
          </Button>
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {newKey ? (
          <NewKeyCallout newKey={newKey} onDismiss={() => setNewKey(null)} />
        ) : null}

        {formOpen ? (
          <ConnectForm
            roles={roles}
            onCancel={() => setFormOpen(false)}
            onCreated={(created) => {
              setNewKey(created);
              setFormOpen(false);
              qc.invalidateQueries({ queryKey: QUERY_KEY });
            }}
          />
        ) : null}

        {revoke.error ? (
          <Alert variant="destructive" aria-live="polite">
            <AlertTitle>Revoke failed</AlertTitle>
            <AlertDescription>{revoke.error.message}</AlertDescription>
          </Alert>
        ) : null}

        {list.isLoading ? (
          <Skeleton className="h-24 w-full" />
        ) : list.error ? (
          <Alert variant="destructive">
            <AlertTitle>Could not load your keys</AlertTitle>
            <AlertDescription>{list.error.message}</AlertDescription>
          </Alert>
        ) : list.data && list.data.items.length > 0 ? (
          <>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Name</TableHead>
                  <TableHead>Role</TableHead>
                  <TableHead>Expires</TableHead>
                  <TableHead>Last used</TableHead>
                  <TableHead className="text-right">Actions</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {list.data.items.map((k) => (
                  <TableRow key={k.id} data-testid="settings-assistant-key-row">
                    <TableCell className="text-xs">
                      {k.label || "Unnamed"}{" "}
                      <span className="font-mono text-muted-foreground">
                        …{k.last4}
                      </span>
                    </TableCell>
                    <TableCell className="text-xs">
                      {k.roles.join(", ")}
                    </TableCell>
                    <TableCell className="font-mono text-xs">
                      {k.expires_at.slice(0, 10)}
                      {new Date(k.expires_at).getTime() < list.dataUpdatedAt
                        ? " (expired)"
                        : ""}
                    </TableCell>
                    <TableCell className="font-mono text-xs">
                      {k.last_used_at ? k.last_used_at.slice(0, 10) : "never"}
                    </TableCell>
                    <TableCell className="text-right">
                      <RowActions
                        label={`Actions for key ending ${k.last4}`}
                        data-testid="settings-assistant-key-actions"
                        items={[
                          {
                            id: "revoke",
                            label: "Revoke",
                            destructive: true,
                            confirmPrompt: `Revoke the key ending ${k.last4}? The assistant using it stops working at once.`,
                            confirmLabel: "Revoke now",
                            onSelect: () => revoke.mutate(k.id),
                            "data-testid": "settings-assistant-key-revoke",
                          },
                        ]}
                      />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <p className="text-xs text-muted-foreground">
              Includes personal API keys you created for scripts. &ldquo;Last
              used&rdquo; is when the key last signed in, so it can trail a
              running assistant by up to an hour.
            </p>
          </>
        ) : (
          <p className="py-4 text-center text-sm text-muted-foreground">
            No assistant is connected.
          </p>
        )}
      </CardContent>
    </Card>
  );
}

function ConnectForm({
  roles,
  onCancel,
  onCreated,
}: {
  // Least access first, so the first is the default.
  roles: string[];
  onCancel: () => void;
  onCreated: (key: NewKey) => void;
}) {
  const [label, setLabel] = useState("AI assistant");
  const [role, setRole] = useState(roles[0]);
  const [days, setDays] = useState(30);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit() {
    setBusy(true);
    setError("");
    try {
      const res = await fetch("/api/me/api-keys", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          label: label.trim(),
          roles: [role],
          ttl_seconds: days * 86400,
        }),
      });
      if (!res.ok) throw await failure(res, "create key");
      onCreated((await res.json()) as NewKey);
    } catch (err) {
      setError((err as Error).message);
      setBusy(false);
    }
  }

  return (
    <div className="space-y-3" data-testid="settings-assistant-form">
      <div className="grid gap-3 sm:grid-cols-3">
        <label className="space-y-1.5 text-sm">
          <span className="font-medium">Name</span>
          <Input
            value={label}
            maxLength={100}
            onChange={(e) => setLabel(e.target.value)}
          />
        </label>
        <label className="space-y-1.5 text-sm">
          <span className="font-medium">Most it may do</span>
          <Select
            value={role}
            onChange={(e) => setRole(e.target.value)}
            data-testid="settings-assistant-role"
          >
            {roles.map((r) => (
              <option key={r} value={r}>
                {r}
              </option>
            ))}
          </Select>
        </label>
        <label className="space-y-1.5 text-sm">
          <span className="font-medium">Expires after</span>
          <Select
            value={days}
            onChange={(e) => setDays(Number(e.target.value))}
            data-testid="settings-assistant-expiry"
          >
            {EXPIRY_DAYS.map((d) => (
              <option key={d} value={d}>
                {d} days
              </option>
            ))}
          </Select>
        </label>
      </div>
      {role === "admin" ? (
        <p className="text-xs text-destructive">
          An admin key can approve the assistant&apos;s own proposals. Use
          grc_engineer unless it needs more.
        </p>
      ) : null}
      {error ? (
        <Alert variant="destructive" aria-live="polite">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}
      <div className="flex justify-end gap-2">
        <Button variant="outline" onClick={onCancel} disabled={busy}>
          Cancel
        </Button>
        <Button
          onClick={submit}
          disabled={busy}
          data-testid="settings-assistant-create"
        >
          {busy ? "Creating..." : "Create key"}
        </Button>
      </div>
    </div>
  );
}

function NewKeyCallout({
  newKey,
  onDismiss,
}: {
  newKey: NewKey;
  onDismiss: () => void;
}) {
  // The browser's own address: web forwards /v1 and /oauth/token.
  const baseURL = window.location.origin;
  return (
    <Alert variant="info" data-testid="settings-assistant-new-key">
      <AlertTitle>Copy the key now</AlertTitle>
      <AlertDescription className="space-y-3">
        <p>
          This is the only time you will see it. It expires on{" "}
          {newKey.expires_at.slice(0, 10)}. Install <code>atlas-mcp</code> first
          (see the MCP server guide).
        </p>
        <Snippet
          title="Key"
          testid="settings-assistant-key"
          text={newKey.bearer_token}
        />
        <p className="font-medium">Claude Code</p>
        <Snippet
          title="1. Save the key: run this, paste the key, press Enter"
          testid="settings-assistant-save-command"
          text={SAVE_KEY_COMMAND}
        />
        <Snippet
          title="2. Add the server"
          testid="settings-assistant-claude-code"
          text={claudeCodeCommand(baseURL)}
        />
        <p className="font-medium">Claude Desktop</p>
        <Snippet
          title="Add to claude_desktop_config.json, then restart"
          testid="settings-assistant-claude-desktop"
          text={claudeDesktopConfig(baseURL, newKey.bearer_token)}
        />
        <Button
          variant="outline"
          size="sm"
          onClick={onDismiss}
          data-testid="settings-assistant-done"
        >
          Done
        </Button>
      </AlertDescription>
    </Alert>
  );
}

function Snippet({
  title,
  text,
  testid,
}: {
  title: string;
  text: string;
  testid: string;
}) {
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between gap-2 text-xs">
        <span>{title}</span>
        <Button
          variant="outline"
          size="sm"
          onClick={() => navigator.clipboard?.writeText(text)}
        >
          Copy
        </Button>
      </div>
      <pre
        className="overflow-x-auto rounded bg-foreground/5 p-2 font-mono text-xs"
        data-testid={testid}
      >
        {text}
      </pre>
    </div>
  );
}
