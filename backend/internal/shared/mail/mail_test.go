package mail

import (
	"net/mail"
	"strings"
	"testing"
)

func TestSubjectCannotAddHeaders(t *testing.T) {
	raw := format("ERP <erp@example.com>", Message{To: "a@example.com", Subject: "Hi\r\nBcc: x@example.com", Body: "one\ntwo"})
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("Bcc") != "" || msg.Header.Get("Subject") != "Hi  Bcc: x@example.com" {
		t.Fatalf("header injection: %v", msg.Header)
	}
}
