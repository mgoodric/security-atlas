package attestation

// IsManual reports whether a control of this implementation type is
// attested by a person (the attest routes accept no other).
func IsManual(implementationType string) bool {
	return implementationType == "manual_attested" || implementationType == "manual_periodic"
}

// Need is what a control's owner has to do for it, and the page that does
// it (#3231). The owner-assignment notification and the needs-attention
// list both use it, so they never ask for different things.
func Need(controlID, implementationType string) (action, link string) {
	if IsManual(implementationType) {
		return "Attest", "/controls/" + controlID + "/attest"
	}
	return "Check evidence source", "/controls/" + controlID
}
