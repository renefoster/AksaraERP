package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

const (
	hello    = "EHLO localhost\n"
	login    = "AUTH PLAIN AHVzZXIAcGFzcw==\n" // \0user\0pass
	envelope = "MAIL FROM:<erp@example.com>\nRCPT TO:<a@example.com>\nDATA\n"
	content  = "From: \"ERP\" <erp@example.com>\nTo: a@example.com\nSubject: Hi\nMIME-Version: 1.0\n" +
		"Content-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: 8bit\n\none\ntwo\n.\n"
)

var message = Message{To: "a@example.com", Subject: "Hi", Body: "one\ntwo"}

func sender(t *testing.T, addr, user string) Sender {
	t.Helper()
	for k, v := range map[string]string{"MAIL_LOG": "", "SMTP_ADDR": addr, "SMTP_USER": user, "SMTP_PASSWORD": "pass", "MAIL_FROM": "ERP <erp@example.com>"} {
		t.Setenv(k, v)
	}
	send, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return send
}

// listen handles one connection to a free port of host.
func listen(t *testing.T, host string, handle func(net.Conn)) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", host+":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		handle(conn)
	}()
	return ln.Addr().String()
}

// smtpServer returns everything the client sent once the connection ends.
// It offers STARTTLS if it has a certificate.
func smtpServer(t *testing.T, host, extension string, cert *tls.Certificate) (addr string, received chan string) {
	received = make(chan string, 1)
	return listen(t, host, func(conn net.Conn) {
		var got strings.Builder
		defer func() { received <- got.String() }()
		in, secure, data := bufio.NewScanner(conn), false, false
		fmt.Fprint(conn, "220 test\r\n")
		for in.Scan() {
			line := in.Text()
			got.WriteString(line + "\n")
			verb, _, _ := strings.Cut(line, " ")
			switch {
			case data:
				if line == "." {
					data = false
					fmt.Fprint(conn, "250 accepted\r\n")
				}
			case verb == "EHLO":
				if cert != nil && !secure {
					fmt.Fprint(conn, "250-test\r\n250 STARTTLS\r\n")
				} else {
					fmt.Fprintf(conn, "250-test\r\n250 %s\r\n", extension)
				}
			case verb == "STARTTLS":
				fmt.Fprint(conn, "220 go\r\n")
				conn = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*cert}})
				in, secure = bufio.NewScanner(conn), true
			case verb == "AUTH":
				fmt.Fprint(conn, "235 welcome\r\n")
			case verb == "DATA":
				data = true
				fmt.Fprint(conn, "354 go\r\n")
			case verb == "QUIT":
				fmt.Fprint(conn, "221 bye\r\n")
				return
			default:
				fmt.Fprint(conn, "250 ok\r\n")
			}
		}
	}), received
}

func TestSend(t *testing.T) {
	// The certificate of httptest is valid for 127.0.0.1 only and the same in every run,
	// which matters because Go reads SSL_CERT_FILE once per process.
	web := httptest.NewTLSServer(nil)
	defer web.Close()
	cert := &web.TLS.Certificates[0]
	roots := filepath.Join(t.TempDir(), "roots.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", roots)

	for _, c := range []struct {
		name, host, user, extension string
		cert                        *tls.Certificate
		err, received               string
	}{
		{name: "plain", host: "127.0.0.1", extension: "HELP", received: hello + envelope + content + "QUIT\n"},
		{name: "STARTTLS and login", host: "127.0.0.1", user: "user", extension: "AUTH PLAIN", cert: cert,
			received: hello + "STARTTLS\n" + hello + login + envelope + content + "QUIT\n"},
		{name: "certificate of another host", host: "127.0.0.2", user: "user", extension: "AUTH PLAIN", cert: cert,
			err: "certificate is valid for 127.0.0.1", received: hello + "STARTTLS\n"},
		{name: "login not offered", host: "127.0.0.1", user: "user", extension: "HELP", err: "does not support AUTH", received: hello},
		// PlainAuth trusts 127.0.0.1 without TLS, but not 127.0.0.2.
		{name: "login without TLS", host: "127.0.0.2", user: "user", extension: "AUTH PLAIN", err: "unencrypted connection", received: hello + "QUIT\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			addr, received := smtpServer(t, c.host, c.extension, c.cert)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := sender(t, addr, c.user)(ctx, message)
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("want error %q, got %v", c.err, err)
			}
			if got := <-received; got != c.received {
				t.Errorf("want\n%s\ngot\n%s", c.received, got)
			}
		})
	}
}

func TestRecipientCannotAddCommands(t *testing.T) {
	// Nothing listens on port 1: the address must be refused before connecting.
	err := sender(t, "127.0.0.1:1", "")(t.Context(), Message{To: "a@example.com>\r\nDATA"})
	if err == nil || !strings.Contains(err.Error(), "CR or LF") {
		t.Fatalf("want a refused address, got %v", err)
	}
}

func TestSilentServer(t *testing.T) {
	for _, want := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(want.Error(), func(t *testing.T) {
			accepted, done := make(chan struct{}), make(chan struct{})
			defer close(done)
			send := sender(t, listen(t, "127.0.0.1", func(net.Conn) {
				close(accepted)
				<-done
			}), "")

			ctx, cancel := context.WithCancel(t.Context())
			if want == context.DeadlineExceeded {
				ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
			}
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- send(ctx, message) }()
			if want == context.Canceled {
				<-accepted
				cancel()
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("want %v, got %v", want, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the send did not stop")
			}
		})
	}
}
