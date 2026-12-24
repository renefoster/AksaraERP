// Package mail sends plain-text email over SMTP, which every email provider offers.
package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strings"
)

type Message struct{ To, Subject, Body string }

type Sender func(context.Context, Message) error

// FromEnv uses SMTP_ADDR (host:port), SMTP_USER, SMTP_PASSWORD and MAIL_FROM.
// MAIL_LOG=true writes mails to the log instead. They contain secret links, so
// that is only for development and must be asked for.
func FromEnv() (Sender, error) {
	if os.Getenv("MAIL_LOG") == "true" {
		return func(_ context.Context, m Message) error {
			slog.Info("mail", "to", m.To, "subject", m.Subject, "body", m.Body)
			return nil
		}, nil
	}
	addr := os.Getenv("SMTP_ADDR")
	if addr == "" {
		return nil, errors.New("set SMTP_ADDR, or MAIL_LOG=true for development")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("SMTP_ADDR: %w", err)
	}
	from, err := mail.ParseAddress(os.Getenv("MAIL_FROM"))
	if err != nil {
		return nil, fmt.Errorf("MAIL_FROM: %w", err)
	}
	var auth smtp.Auth
	if user := os.Getenv("SMTP_USER"); user != "" {
		auth = smtp.PlainAuth("", user, os.Getenv("SMTP_PASSWORD"), host) // refuses to run without TLS
	}
	return func(ctx context.Context, m Message) error {
		err := send(ctx, addr, host, auth, from.Address, m.To, format(from.String(), m))
		if err != nil && ctx.Err() != nil {
			return fmt.Errorf("%w: %w", ctx.Err(), err) // err alone only says that the connection was closed
		}
		return err
	}, nil
}

// send is smtp.SendMail, which has no timeout, but stops when ctx ends.
func send(ctx context.Context, addr, host string, auth smtp.Auth, from, to string, msg []byte) error {
	if strings.ContainsAny(from+to, "\r\n") {
		return errors.New("mail address must not contain CR or LF")
	}
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			return err
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("the SMTP server does not support AUTH")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func format(from string, m Message) []byte {
	subject := mime.QEncoding.Encode("utf-8", strings.NewReplacer("\r", " ", "\n", " ").Replace(m.Subject))
	body := strings.ReplaceAll(m.Body, "\n", "\r\n")
	return []byte("From: " + from + "\r\nTo: " + m.To + "\r\nSubject: " + subject +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" + body + "\r\n")
}
