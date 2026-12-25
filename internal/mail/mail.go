// Package mail sends sign-in emails over SMTP or through WeMail's API. With neither set up it
// prints the link to the server log, which is all you need locally or on a box only you use.
package mail

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	netmail "net/mail"
	"net/smtp"
	"net/url"
	"strings"
	"time"
)

const (
	subject = "Your Shyup sign-in link"
	timeout = 20 * time.Second
)

func loginText(link string) string {
	return "Here's your link to sign in to Shyup:\n\n" + link +
		"\n\nIt works once and expires in 15 minutes. If you didn't ask for it, ignore this email.\n"
}

type Mailer interface {
	SendLoginLink(ctx context.Context, to, link string) error
}

// FromEnv picks the mailer. sends is false when links are only printed.
func FromEnv(getenv func(string) string) (mailer Mailer, sends bool, err error) {
	smtpURL, key, inbox := getenv("SHYUP_SMTP_URL"), getenv("SHYUP_WEMAIL_API_KEY"), getenv("SHYUP_WEMAIL_INBOX_ID")
	switch {
	case smtpURL != "" && (key != "" || inbox != ""):
		return nil, false, errors.New("set up email with SHYUP_SMTP_URL or SHYUP_WEMAIL_*, not both")
	case smtpURL != "":
		m, err := newSMTP(smtpURL, getenv("SHYUP_SMTP_FROM"))
		return m, true, err
	case key == "" && inbox == "":
		return logMailer{}, false, nil
	case key == "" || inbox == "":
		return nil, false, errors.New("set both SHYUP_WEMAIL_API_KEY and SHYUP_WEMAIL_INBOX_ID, or neither")
	}
	base := getenv("SHYUP_WEMAIL_URL")
	if base == "" {
		base = "https://wemail.now"
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, false, errors.New("SHYUP_WEMAIL_URL must be a URL like https://wemail.now")
	}
	return weMail{
		endpoint: u.JoinPath("/api/v1/messages").String(),
		key:      key, inbox: inbox, bypass: getenv("SHYUP_WEMAIL_VERCEL_BYPASS"),
		client: &http.Client{
			Timeout: timeout,
			// A redirect means a login page, not the API. Following it could turn an unsent message into a 200.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, true, nil
}

type logMailer struct{}

func (logMailer) SendLoginLink(_ context.Context, to, link string) error {
	log.Printf("Sign-in link for %s: %s", to, link)
	return nil
}

type weMail struct {
	endpoint, key, inbox string
	bypass               string // gets past Vercel's deployment protection, for a WeMail that isn't public
	client               *http.Client
}

func (m weMail) SendLoginLink(ctx context.Context, to, link string) error {
	body, err := json.Marshal(map[string]any{
		"inbox_id": m.inbox, "to": []string{to}, "subject": subject, "text": loginText(link),
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+m.key)
	req.Header.Set("Content-Type", "application/json")
	if m.bypass != "" {
		req.Header.Set("x-vercel-protection-bypass", m.bypass)
	}
	res, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("send through WeMail: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		// The reply can quote the message, sign-in link included, so it stays out of the log.
		return fmt.Errorf("WeMail refused the message: %s", res.Status)
	}
	return nil
}

type smtpMailer struct {
	host, addr string
	implicit   bool // TLS from the start (smtps://) rather than STARTTLS
	auth       smtp.Auth
	from       *netmail.Address
}

func newSMTP(rawURL, from string) (*smtpMailer, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "smtp" && u.Scheme != "smtps") || u.Hostname() == "" {
		// The URL holds a password, so don't quote it.
		return nil, errors.New("SHYUP_SMTP_URL must look like smtp://user:password@host:587 or smtps://user:password@host:465")
	}
	address, err := netmail.ParseAddress(from)
	if err != nil {
		return nil, errors.New("set SHYUP_SMTP_FROM to the sender, like shyup@example.com")
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"smtp": "587", "smtps": "465"}[u.Scheme]
	}
	m := &smtpMailer{host: u.Hostname(), addr: net.JoinHostPort(u.Hostname(), port), implicit: u.Scheme == "smtps", from: address}
	if u.User != nil {
		password, _ := u.User.Password()
		m.auth = smtp.PlainAuth("", u.User.Username(), password, m.host)
	}
	return m, nil
}

func (m *smtpMailer) SendLoginLink(ctx context.Context, to, link string) error {
	if err := m.send(ctx, to, link); err != nil {
		return fmt.Errorf("send over SMTP: %w", err)
	}
	return nil
}

func (m *smtpMailer) send(ctx context.Context, to, link string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", m.addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	config := &tls.Config{ServerName: m.host}
	if m.implicit {
		conn = tls.Client(conn, config)
	}
	client, err := smtp.NewClient(conn, m.host)
	if err != nil {
		return err
	}
	if !m.implicit {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(config); err != nil {
				return err
			}
		} else if !isLoopback(m.host) {
			return errors.New("the server doesn't offer STARTTLS, so the sign-in link would travel unencrypted")
		}
	}
	if m.auth != nil {
		if err := client.Auth(m.auth); err != nil {
			return err
		}
	}
	if err := client.Mail(m.from.Address); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	message := strings.Join([]string{
		"From: " + m.from.String(),
		"To: <" + to + ">",
		"Subject: " + mime.QEncoding.Encode("utf-8", subject),
		"Date: " + time.Now().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"",
		strings.ReplaceAll(loginText(link), "\n", "\r\n"),
	}, "\r\n")
	if _, err := w.Write([]byte(message)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	client.Quit() // the message is already accepted
	return nil
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
