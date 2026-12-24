"use client";

// #3327 — rename or remove a framework your organisation uploaded. The
// platform refuses both while anything uses it and says what does; removal
// shows what goes with it before it asks.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogCancelButton,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPortal,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import {
  FrameworkInUseError,
  type FrameworkRemoval,
  type FrameworkTarget,
  previewRemoval,
  removeFramework,
  renameFramework,
} from "@/lib/api/framework-import";
import { goesWith, describeUse } from "@/lib/framework-removal";

function InUse({ removal }: { removal: FrameworkRemoval }) {
  return (
    <Alert variant="destructive" data-testid="framework-in-use">
      <AlertDescription>
        <p>
          {removal.framework} is in use, so it can&apos;t be renamed or removed.
        </p>
        <ul className="mt-2 list-disc pl-5">
          {removal.uses.map((u) => (
            <li key={u.kind}>
              {describeUse(u.kind, u.count)}: {u.names.join(", ")}
              {u.count > u.names.length
                ? ` and ${u.count - u.names.length} more`
                : ""}
            </li>
          ))}
        </ul>
        {removal.way_out ? <p className="mt-2">{removal.way_out}</p> : null}
      </AlertDescription>
    </Alert>
  );
}

function ChangeError({ error }: { error: Error | null }) {
  if (!error) return null;
  if (error instanceof FrameworkInUseError) {
    return <InUse removal={error.removal} />;
  }
  return (
    <Alert variant="destructive">
      <AlertDescription>{error.message}</AlertDescription>
    </Alert>
  );
}

export function RenameFramework({
  frameworkId,
  name,
}: {
  frameworkId: string;
  name: string;
}) {
  const [open, setOpen] = useState(false);
  const [next, setNext] = useState(name);
  const queryClient = useQueryClient();
  const inputId = useId();
  const rename = useMutation({
    mutationFn: () => renameFramework(frameworkId, next),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["frameworks"] });
      setOpen(false);
    },
  });

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (o) setNext(name);
        rename.reset();
        setOpen(o);
      }}
    >
      <DialogTrigger
        render={(props) => (
          <Button
            {...props}
            variant="outline"
            size="sm"
            aria-label={`Rename ${name}`}
          >
            Rename
          </Button>
        )}
      />
      <DialogPortal>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Rename {name}</DialogTitle>
            <DialogDescription>
              Possible while nothing uses the framework. Later versions are
              uploaded under the new name.
            </DialogDescription>
          </DialogHeader>
          <form
            className="mt-4 space-y-3"
            onSubmit={(e) => {
              e.preventDefault();
              rename.mutate();
            }}
          >
            <div className="space-y-1.5">
              <label htmlFor={inputId} className="text-sm font-medium">
                New name
              </label>
              <Input
                id={inputId}
                value={next}
                maxLength={200}
                required
                disabled={rename.isPending}
                onChange={(e) => {
                  setNext(e.target.value);
                  rename.reset();
                }}
              />
            </div>
            <ChangeError error={rename.error} />
            <DialogFooter>
              <DialogCancelButton />
              <Button type="submit" disabled={rename.isPending}>
                {rename.isPending ? "Saving…" : "Save name"}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </DialogPortal>
    </Dialog>
  );
}

export function RemoveFramework({
  target,
  label,
}: {
  target: FrameworkTarget;
  // Names the framework, and the version when only one goes.
  label: string;
}) {
  const [open, setOpen] = useState(false);
  const queryClient = useQueryClient();
  const preview = useQuery({
    queryKey: ["framework-removal", target],
    queryFn: () => previewRemoval(target),
    enabled: open,
    gcTime: 0,
    // Ask again each time the dialog opens: the query stays mounted while it
    // is closed, so gcTime alone would keep the last answer.
    staleTime: 0,
  });
  const remove = useMutation({
    mutationFn: (shown: FrameworkRemoval) => removeFramework(target, shown),
    onSuccess: async () => {
      setOpen(false);
      await queryClient.invalidateQueries({ queryKey: ["frameworks"] });
    },
    // A refusal means the list on screen is out of date.
    onError: () => void preview.refetch(),
  });
  const what = preview.data;
  const inUse = (what?.uses.length ?? 0) > 0;

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        remove.reset();
        setOpen(o);
      }}
    >
      <DialogTrigger
        render={(props) => (
          <Button
            {...props}
            variant="outline"
            size="sm"
            aria-label={`Remove ${label}`}
          >
            Remove
          </Button>
        )}
      />
      <DialogPortal>
        <DialogContent data-testid="framework-remove-dialog">
          <DialogHeader>
            <DialogTitle>Remove {label}?</DialogTitle>
            <DialogDescription>
              Removal can&apos;t be undone. The audit log keeps a record.
            </DialogDescription>
          </DialogHeader>
          <div className="mt-4 space-y-3 text-sm">
            {preview.isLoading ? <p>Checking what uses it…</p> : null}
            {preview.error ? <ChangeError error={preview.error} /> : null}
            {what && !inUse ? (
              <>
                <p>This removes:</p>
                <ul className="list-disc pl-5">
                  {goesWith(what).map((line) => (
                    <li key={line}>{line}</li>
                  ))}
                </ul>
                {what.new_current ? (
                  <p>Version {what.new_current} becomes the current one.</p>
                ) : null}
              </>
            ) : null}
            <ChangeError error={remove.error} />
            {/* A refusal that names no uses (the list changed) is followed by
                a fresh preview; one that does has already listed them. */}
            {what && inUse && !(remove.error instanceof FrameworkInUseError) ? (
              <InUse removal={what} />
            ) : null}
          </div>
          <DialogFooter>
            <DialogCancelButton />
            {what && !inUse ? (
              <Button
                variant="destructive"
                disabled={remove.isPending || preview.isFetching}
                onClick={() => remove.mutate(what)}
              >
                {remove.isPending
                  ? "Removing…"
                  : what.whole_framework
                    ? "Remove framework"
                    : "Remove version"}
              </Button>
            ) : null}
          </DialogFooter>
        </DialogContent>
      </DialogPortal>
    </Dialog>
  );
}
