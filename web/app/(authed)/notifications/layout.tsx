// #3231 — the document title for /notifications; the page is a client
// component, so the metadata lives in this server-component layout.

import type { Metadata } from "next";

import { PAGE_TITLES } from "@/lib/page-titles";

export const metadata: Metadata = {
  title: PAGE_TITLES["/notifications"],
};

export default function NotificationsLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return children;
}
