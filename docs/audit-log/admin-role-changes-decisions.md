# Admin role and membership changes: decisions

- An admin removal is its own column, `users.membership_removed_at`. It cannot
  be inferred from `status` and `active`: a SCIM deactivation after a removal
  leaves the same values as a plain deprovision.
- SCIM keeps writing `active` and is answered as before. Only `status`, which
  decides sign-in, is held. Refusing the request would make the identity
  provider retry and stop its other attribute updates.
- A group-derived role an admin keeps is not converted to manual. To make it
  manual, remove it and add it again before the next group sync.
- A role save does not insert a requested role that a group had given the user
  when the save began, so a group removal during the save stands. A removal that
  committed before the request arrived cannot be told from the admin adding the
  role, and is added as manual.
  If another admin removes such a group-given role while the save waits, that
  removal also stands: the save does not insert it again.
- In the activity list, a SCIM replace, patch or reactivation of a removed
  membership says the account was left disabled. Deactivations keep their own
  sentence. Readers who get no payload still see the plain sentence.
- A SCIM update after which an account that could sign in no longer can is a
  deactivation whatever `active` says: sessions and keys are revoked, the
  last-admin alert runs, and the last usable super admin gets 409. It is audited
  as `user.deprovision`, not as a reactivation, because the account is off. An
  account reaches this only if it was restored without clearing the removal.
- Known limit: an identity provider can create accounts, so a removal does not
  stop it from adding the person again.
- The revoke row is still written when the role stays, with
  `detail.role_removed=false`, as deleting an SSO configuration already does.
- A missing tenant is 404 only across tenants. The caller's own tenant having
  no row stays a 500.

detection_tier_actual: manual_review
detection_tier_target: integration
