package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	sestypes "github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

// SESAPI is the subset of the SES v2 client that is used.
type SESAPI interface {
	SendEmail(ctx context.Context, in *sesv2.SendEmailInput, opts ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// SESMailer sends through the Amazon SES API with the task role; in a cell
// without Internet access it uses the "email" interface endpoint.
type SESMailer struct {
	Client           SESAPI
	From             string
	ConfigurationSet string
}

// Send implements Mailer.
func (m SESMailer) Send(ctx context.Context, mail Mail) error {
	utf8 := aws.String("UTF-8")
	in := &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(m.From),
		Destination:      &sestypes.Destination{ToAddresses: mail.To},
		Content: &sestypes.EmailContent{Simple: &sestypes.Message{
			Subject: &sestypes.Content{Data: aws.String(mail.Subject), Charset: utf8},
			Body: &sestypes.Body{
				Text: &sestypes.Content{Data: aws.String(mail.Text), Charset: utf8},
				Html: &sestypes.Content{Data: aws.String(mail.HTML), Charset: utf8},
			},
		}},
	}
	if m.ConfigurationSet != "" {
		in.ConfigurationSetName = aws.String(m.ConfigurationSet)
	}
	_, err := m.Client.SendEmail(ctx, in)
	return err
}

// SMTPMailer sends through an SMTP relay, for example the customer's own
// relay in a Customer-Hosted Cell. STARTTLS is required (or implicit TLS on
// port 465); credentials are optional.
type SMTPMailer struct {
	Addr     string // host:port
	From     string
	Username string
	Password func(ctx context.Context) (string, error) // nil: no authentication
}

// Send implements Mailer.
func (m SMTPMailer) Send(ctx context.Context, mail Mail) error {
	host, port, err := net.SplitHostPort(m.Addr)
	if err != nil {
		return permanentError{"notify: SMTP address must be host:port"}
	}
	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dialer := &net.Dialer{Deadline: deadline}
	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	if port == "465" {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", m.Addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", m.Addr)
	}
	if err != nil {
		return fmt.Errorf("notify: connect to SMTP relay: %w", err)
	}
	_ = conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = c.Close() }()
	if port != "465" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return permanentError{"notify: the SMTP relay does not offer STARTTLS"}
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if m.Password != nil {
		pw, err := m.Password(ctx)
		if err != nil {
			return err
		}
		if err := c.Auth(smtp.PlainAuth("", m.Username, pw, host)); err != nil {
			return err
		}
	}
	if err := c.Mail(m.From); err != nil {
		return err
	}
	for _, to := range mail.To {
		if err := c.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(buildMIME(m.From, mail, time.Now())); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// buildMIME writes a multipart/alternative message with UTF-8 parts.
func buildMIME(from string, mail Mail, now time.Time) []byte {
	var b bytes.Buffer
	var rnd [12]byte
	_, _ = rand.Read(rnd[:])
	boundary := "ct-" + hex.EncodeToString(rnd[:])
	domain := from[strings.LastIndex(from, "@")+1:]
	header := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	header("From", from)
	header("To", strings.Join(mail.To, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", mail.Subject))
	header("Date", now.UTC().Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(rnd[:])+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	for _, part := range []struct{ ctype, body string }{{"text/plain", mail.Text}, {"text/html", mail.HTML}} {
		b.WriteString("--" + boundary + "\r\n")
		header("Content-Type", part.ctype+"; charset=UTF-8")
		header("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		qp := quotedprintable.NewWriter(&b)
		_, _ = qp.Write([]byte(part.body))
		_ = qp.Close()
		b.WriteString("\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes()
}

// LogMailer writes messages to the log instead of sending them; local only.
type LogMailer struct {
	Logger *slog.Logger
}

// Send implements Mailer.
func (m LogMailer) Send(ctx context.Context, mail Mail) error {
	if len(mail.To) == 0 {
		return errors.New("notify: no recipients")
	}
	m.Logger.InfoContext(ctx, "e-mail (log transport)", slog.Any("to", mail.To), slog.String("subject", mail.Subject),
		slog.String("text", mail.Text))
	return nil
}
