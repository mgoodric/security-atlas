"use client";

// #3231 — the caller's in-app notifications (GET /v1/me/notifications),
// unread first. Every digest (email, Slack, webhook) links here.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect } from "react";

import { ListLoadingSkeleton } from "@/components/list/loading-skeleton";
import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Timestamp } from "@/components/ui/timestamp";
import { listNotifications } from "@/lib/api/audit";
import { APIError } from "@/lib/api/base";
import { notificationView } from "@/lib/notification-view";
import { PAGE_TITLES } from "@/lib/page-titles";

async function markRead(id: string): Promise<void> {
  const res = await fetch(`/api/notifications/${encodeURIComponent(id)}/read`, {
    method: "PATCH",
  });
  if (!res.ok) throw new Error(`Could not mark as read (${res.status})`);
}

export default function NotificationsPage() {
  const router = useRouter();
  const queryClient = useQueryClient();
  const q = useQuery({
    queryKey: ["notifications"],
    queryFn: listNotifications,
  });
  const read = useMutation({
    mutationFn: markRead,
    onSuccess: () =>
      queryClient.invalidateQueries({ queryKey: ["notifications"] }),
  });

  useEffect(() => {
    if (q.error instanceof APIError && q.error.status === 401) {
      router.push("/login?from=/notifications");
    }
  }, [q.error, router]);

  const rows = q.data?.notifications ?? [];

  return (
    <PageShell
      title={PAGE_TITLES["/notifications"]}
      subtitle="What has been sent to you, unread first."
      data-testid="notifications-page"
    >
      {read.isError ? (
        <p role="alert" className="text-xs text-destructive">
          {read.error.message}
        </p>
      ) : null}
      <div className="rounded-xl border bg-card px-4 py-2">
        {q.isLoading ? (
          <ListLoadingSkeleton />
        ) : q.isError ? (
          <Alert variant="destructive">
            <AlertTitle>Could not load notifications</AlertTitle>
            <AlertDescription>{(q.error as Error).message}</AlertDescription>
          </Alert>
        ) : rows.length === 0 ? (
          <p className="py-10 text-center text-sm text-muted-foreground">
            You have no notifications.
          </p>
        ) : (
          <ul className="divide-y divide-foreground/5">
            {rows.map((n) => {
              const view = notificationView(n);
              return (
                <li
                  key={n.id}
                  className="space-y-1 py-3 text-sm"
                  data-testid="notification-row"
                  data-type={n.type}
                >
                  <div className="flex flex-wrap items-center gap-2">
                    {n.read_at ? null : <Badge variant="info">Unread</Badge>}
                    <span className="font-medium">{view.heading}</span>
                    <span className="text-xs text-muted-foreground">
                      <Timestamp value={n.created_at} style="date" />
                    </span>
                    {n.read_at ? null : (
                      <Button
                        variant="outline"
                        size="sm"
                        className="ml-auto"
                        disabled={read.isPending}
                        onClick={() => read.mutate(n.id)}
                        data-testid="notification-mark-read"
                      >
                        Mark read
                      </Button>
                    )}
                  </div>
                  <ul className="space-y-1">
                    {view.lines.map((line, i) => (
                      <li key={i}>
                        {line.href ? (
                          <Link
                            href={line.href}
                            className="hover:underline"
                            data-testid="notification-link"
                          >
                            {line.action ? `${line.action}: ` : ""}
                            {line.text}
                          </Link>
                        ) : (
                          line.text
                        )}
                      </li>
                    ))}
                  </ul>
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </PageShell>
  );
}
