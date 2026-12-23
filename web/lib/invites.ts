// #3225 — local invites: the shapes of /v1/admin/users/invites and the
// password policy the platform enforces (internal/auth/password/policy.go).

export const PASSWORD_MIN = 12;
export const PASSWORD_MAX = 128;
export const PASSWORD_RULES = `must be ${PASSWORD_MIN} to ${PASSWORD_MAX} characters and must not be your email address`;

export type Invite = {
  invited_by: string;
  id: string;
  email: string;
  display_name: string;
  role: string;
  expires_at: string;
  created_at: string;
  expired: boolean;
  // Why the link no longer works, apart from expiry.
  unusable?: "sender_not_admin" | "account_exists";
};

export type InviteList = {
  items: Invite[];
  enabled: boolean;
  email_available: boolean;
};

export type IssuedInvite = {
  invite: Invite;
  token: string;
  email_sent: boolean;
};

// inviteLink is the link to hand over. The token goes in the fragment so it
// is never sent to a server.
export function inviteLink(origin: string, token: string): string {
  return `${origin}/login/invite#${token}`;
}

// #3226: a password reset link, built here for the same reason as the invite
// link; the token rides in the fragment.
export function resetLink(origin: string, token: string): string {
  return `${origin}/login/reset#${token}`;
}
