package email

import (
	"fmt"
	"html"
	"strings"
)

const inviteSubject = "You are invited to security-atlas"

// BuildInvite builds the local-invite email (#3225). The link is the only
// secret in it; the inviter's free text (the invitee's name) is left out, so
// the message carries nothing an admin can turn into arbitrary mail content.
func BuildInvite(recipient, link string) (Message, error) {
	recipient = stripHeaderValue(strings.TrimSpace(recipient))
	if recipient == "" {
		return Message{}, fmt.Errorf("email: invite recipient empty")
	}
	body := "<!doctype html><html><body>" +
		"<p>Hello,</p>" +
		"<p>You have been invited to security-atlas.</p>" +
		fmt.Sprintf(`<p><a href="%s">Set your password</a> to sign in.</p>`, html.EscapeString(link)) +
		"<p>The link works once and expires after seven days.</p>" +
		"</body></html>"
	return Message{Recipient: recipient, Subject: inviteSubject, HTMLBody: body}, nil
}
