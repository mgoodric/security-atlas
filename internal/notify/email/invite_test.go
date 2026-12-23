package email

import (
	"strings"
	"testing"
)

func TestBuildInvite(t *testing.T) {
	t.Parallel()
	msg, err := BuildInvite("new@example.test\r\nBcc: x@example.test", `https://atlas.example.test/login/invite#a.b"><script>`)
	if err != nil {
		t.Fatalf("BuildInvite: %v", err)
	}
	if strings.ContainsAny(msg.Recipient, "\r\n") {
		t.Errorf("recipient keeps CR/LF: %q", msg.Recipient)
	}
	if strings.Contains(msg.HTMLBody, "<script>") {
		t.Errorf("link not escaped: %s", msg.HTMLBody)
	}
	if !strings.Contains(msg.HTMLBody, "https://atlas.example.test/login/invite#a.b") {
		t.Errorf("link missing: %s", msg.HTMLBody)
	}
	if _, err := BuildInvite("  ", "x"); err == nil {
		t.Error("empty recipient accepted")
	}
}
