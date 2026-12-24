package adminusers

// SetBeforeRevokeCommitForTest installs a hook that Revoke runs after its
// last-admin check and before it commits (#2261).
func (h *Handler) SetBeforeRevokeCommitForTest(fn func()) *Handler {
	h.beforeRevokeCommit = fn
	return h
}

// SetBeforeRolesReplaceForTest installs a hook that PatchRoles runs under the
// roster lock before it deletes the roles (#3311).
func (h *Handler) SetBeforeRolesReplaceForTest(fn func()) *Handler {
	h.beforeRolesReplace = fn
	return h
}
