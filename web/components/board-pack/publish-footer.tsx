// Slice 043 — publish footer (per Plans/_archive/mockups/board-pack.html footer).
//
// The publish button is disabled until every fixed section is approved
// (AC-6 + slice 032 decision D6). The platform enforces the gate too —
// the UI gate is defense-in-depth + a clearer affordance ("not ready"
// banner names the unapproved sections).
//
// A published pack shows the frozen state — the approver name and a
// note that the artifact is immutable (AC-7). `published_by` is the name
// the approver typed, or an actor reference; <Person freeText> resolves
// a reference and shows a typed name as written (#2385).

"use client";

import { useMutation } from "@tanstack/react-query";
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
import { Person } from "@/components/ui/person";
import { APIError } from "@/lib/api/base";
import { BoardPack, publishBoardPack } from "@/lib/api/board";

type PublishFooterProps = {
  packID: string;
  isPublished: boolean;
  allApproved: boolean;
  canApprove: boolean;
  publishedBy?: string;
  publishedAt?: string;
  unapprovedTitles: string[];
  // Why the pack cannot be published whatever its approvals, if it cannot.
  blockedReason?: string;
  onPublished: (pack: BoardPack) => void;
  // A refused publish may mean the pack changed under the page.
  onRefused: () => void;
};

export function PublishFooter({
  packID,
  isPublished,
  allApproved,
  canApprove,
  publishedBy,
  publishedAt,
  unapprovedTitles,
  blockedReason,
  onPublished,
  onRefused,
}: PublishFooterProps) {
  const [publisher, setPublisher] = useState("");

  const publish = useMutation({
    mutationFn: () => publishBoardPack(packID, publisher),
    onSuccess: onPublished,
    onError: (err) => {
      if (err instanceof APIError && err.status === 409) onRefused();
    },
  });

  if (isPublished) {
    return (
      <Card
        id="publish-footer"
        className="border-pass/25"
        data-testid="publish-footer-published"
      >
        <CardHeader>
          <CardTitle>Published</CardTitle>
          <CardDescription>
            This pack is frozen and immutable. Published by{" "}
            {publishedBy ? (
              <Person
                id={publishedBy}
                freeText
                className="font-medium"
                testId="publish-footer-published-by"
              />
            ) : (
              <span className="font-medium">unknown</span>
            )}
            {publishedAt ? ` on ${publishedAt}` : ""}.
          </CardDescription>
        </CardHeader>
      </Card>
    );
  }

  if (!canApprove) {
    return (
      <Card id="publish-footer" data-testid="publish-footer-readonly">
        <CardHeader>
          <CardTitle>Publish</CardTitle>
          <CardDescription>
            Publishing this pack requires the approver role.
          </CardDescription>
        </CardHeader>
      </Card>
    );
  }

  return (
    <Card
      id="publish-footer"
      className="border-brand/30"
      data-testid="publish-footer-draft"
    >
      <CardHeader>
        <CardTitle>Approve and publish</CardTitle>
        <CardDescription>
          Publishing freezes the pack at the current data snapshot. Every
          section must be approved first.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-3">
        {!allApproved && (
          <Alert data-testid="publish-not-ready">
            <AlertTitle>Not ready to publish</AlertTitle>
            <AlertDescription>
              Approve the following section
              {unapprovedTitles.length === 1 ? "" : "s"} above before
              publishing: {unapprovedTitles.join(", ")}.
            </AlertDescription>
          </Alert>
        )}
        <form
          className="flex flex-wrap items-end gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            if (publisher && !blockedReason) publish.mutate();
          }}
        >
          <div className="space-y-1">
            <label className="text-sm font-medium text-foreground">
              Approver name
            </label>
            <Input
              value={publisher}
              placeholder="e.g. Sam Rivera (CISO)"
              onChange={(e) => setPublisher(e.target.value)}
              className="w-64"
              data-testid="publish-approver-input"
            />
          </div>
          <Button
            type="submit"
            disabled={
              !allApproved || !!blockedReason || !publisher || publish.isPending
            }
            aria-describedby={blockedReason ? "publish-blocked" : undefined}
            data-testid="publish-submit"
          >
            {publish.isPending ? "Publishing…" : "Approve & publish"}
          </Button>
          {blockedReason && (
            <p
              id="publish-blocked"
              className="self-center text-sm text-destructive"
              data-testid="publish-blocked"
            >
              {blockedReason}
            </p>
          )}
        </form>
        {publish.isError && (
          <Alert variant="destructive">
            <AlertTitle>Publish failed</AlertTitle>
            <AlertDescription>
              {publish.error instanceof APIError
                ? publish.error.message
                : "Unexpected error."}
            </AlertDescription>
          </Alert>
        )}
      </CardContent>
    </Card>
  );
}
