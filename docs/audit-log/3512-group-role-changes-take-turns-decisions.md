# 3512 — every group-role change takes the roster lock

detection_tier_actual: none
detection_tier_target: none

| #   | Decision                                                                                                                                                                                            | Why                                                                                                               |
| --- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------- |
| D1  | The resolver reads first without the lock, and takes it only when the roles this source derives differ from the roles its mappings resolve. Under the lock it reads both again and plans from that. | A sign-in that changes nothing keeps the #2273 behaviour and runs the same queries as before.                     |
| D2  | The only admin, whose groups no longer include the admin mapping, still takes the lock at each sign-in, although the guard keeps the role.                                                          | Whether the revoke is suppressed depends on the admin count, which is read under the lock. Unchanged from before. |
| D3  | A sign-in waits at most 5 seconds for the lock, then answers 503 with the usual "start again" message. It never continues with the old roles.                                                       | The changes holding the lock are short transactions.                                                              |
| D4  | A SCIM re-derivation has no time limit of its own.                                                                                                                                                  | Its group change is already committed, so it waits until the roles can follow.                                    |
| D5  | Under the lock, a sign-in checks again that the account may sign in, and is refused with the usual 401 if not.                                                                                      | The account is checked again when the sign-in has its turn.                                                       |
