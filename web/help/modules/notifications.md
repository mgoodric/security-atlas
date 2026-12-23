---
id: notifications
title: Notifications
routes: [/notifications]
terms: [owner]
diagrams: []
---

Notifications tell you about things that now need you, without you having
to go looking. This page lists what has been sent to you: unread first,
newest first, then the ones you have read, also newest first. The email,
Slack and webhook digests link here.

## What this page shows

Each notification, with the date it was sent. When someone makes you the
owner of a control, the notification names each control, says what is
needed from you and links to where you do it. For a control attested by
a person, that is its attestation form. **Load more** shows the next ones in
that order.

**Mark read** clears a notification from your unread count. It changes
nothing about the work: that stays on your Needs attention list until it
is done.

## Choosing what you receive

Under Settings, Notifications, you can turn each listed kind off for the app,
email, Slack or webhook. Email, Slack and webhook digests are sent only when
you have turned them on.

Each switch works on its own. Turning the **in-app** switch off for a kind
hides it from this page and from your unread count; email, Slack and webhook
still send it where they are on. Such a digest links to this page, which does
not list the kind until you turn in-app on again. Because you cannot mark a
hidden notification read, each channel does not keep counting it. It can count
it a second time if it was created shortly before a digest. If you change that
channel's switch for the kind, it counts all unread ones of that kind again,
after each change.

For most kinds, turning the app on again shows what was sent while it was off.
**Control owner assignments** and **stale evidence** are different: they are
not created at all while the app is off for them, so they do not come back and
no digest includes them, even on a channel that is on.

The switches cover audit-period assignments, policy acknowledgements due, risk
reviews overdue, control drift, audit-note replies, stale evidence and new
control ownership. These kinds have no switch and are always listed here:
decision overdue, access review due, security training overdue, offboarding
overdue, backup failed, and the alert to a super-admin that a tenant has lost
its last admin.

## Who can do what

- **See and mark read**: everyone, for their own notifications only.
