import { redirect } from "next/navigation";

import { authorizeReturn } from "@/lib/auth/authorize-return";

import { ContinueToApp } from "./continue-to-app";

// #3519 — the step between a password sign-in and /oauth/authorize (see
// afterSignIn). Anything but this install's authorize request goes to /login.
export default async function ContinuePage({
  searchParams,
}: {
  searchParams: Promise<{ from?: string | string[] }>;
}) {
  const back = authorizeReturn((await searchParams).from);
  if (!back) redirect("/login");

  return (
    <div className="flex min-h-screen items-center justify-center bg-muted/30 p-4">
      <ContinueToApp to={back} />
    </div>
  );
}
