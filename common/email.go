package common

import (
	"cmp"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MailOptionKeys are the options MailSettings is made of.
var MailOptionKeys = []string{
	"EmailProvider", "SMTPServer", "SMTPPort", "SMTPAccount", "SMTPFrom", "SMTPToken", "SMTPSSLEnabled", "SMTPStartTLSEnabled",
	"SMTPInsecureSkipVerify", "SMTPForceAuthLogin", "ResendApiKey", "ResendFrom",
}

// MailSettings decide how mail is sent: those in force (CurrentMailSettings),
// or what they would be after a change (With), which can be tried before it is
// saved. A delivery uses one copy throughout, even if the administrator edits
// the settings during the handshake.
type MailSettings struct {
	Provider string

	Server             string
	Port               int
	Account            string
	From               string
	Token              string
	SSL                bool
	StartTLS           bool
	InsecureSkipVerify bool
	ForceAuthLogin     bool

	ResendAPIKey string
	ResendFrom   string

	systemName string // not a mail option: a test email proves nothing about it
}

func CurrentMailSettings() MailSettings {
	OptionMapRWMutex.RLock()
	defer OptionMapRWMutex.RUnlock()
	return MailSettings{
		Provider: OptionMap["EmailProvider"],
		Server:   SMTPServer, Port: SMTPPort, Account: SMTPAccount, From: SMTPFrom, Token: SMTPToken,
		SSL: SMTPSSLEnabled, StartTLS: SMTPStartTLSEnabled, InsecureSkipVerify: SMTPInsecureSkipVerify, ForceAuthLogin: SMTPForceAuthLogin,
		ResendAPIKey: OptionMap["ResendApiKey"], ResendFrom: OptionMap["ResendFrom"],
		systemName: SystemName,
	}
}

// With returns the settings after options, read as they are when saved options
// are loaded. Other options are ignored.
func (settings MailSettings) With(options map[string]string) MailSettings {
	for key, value := range options {
		switch key {
		case "EmailProvider":
			settings.Provider = value
		case "SMTPServer":
			settings.Server = value
		case "SMTPPort":
			settings.Port, _ = strconv.Atoi(value)
		case "SMTPAccount":
			settings.Account = value
		case "SMTPFrom":
			settings.From = value
		case "SMTPToken":
			settings.Token = value
		case "SMTPSSLEnabled":
			settings.SSL = value == "true"
		case "SMTPStartTLSEnabled":
			settings.StartTLS = value == "true"
		case "SMTPInsecureSkipVerify":
			settings.InsecureSkipVerify = value == "true"
		case "SMTPForceAuthLogin":
			settings.ForceAuthLogin = value == "true"
		case "ResendApiKey":
			settings.ResendAPIKey = value
		case "ResendFrom":
			settings.ResendFrom = value
		}
	}
	return settings
}

// Configured reports whether there is a mail service to send with; whether it
// works, only a mail can tell.
func (settings MailSettings) Configured() bool {
	if settings.Provider == "resend" {
		return ValidateResendConfiguration(settings.ResendAPIKey, settings.ResendFrom) == nil
	}
	return settings.Server != "" && (settings.From != "" || settings.Account != "")
}

// MailUnconfirmedError is a failure after the whole mail was handed over: the
// answer of the mail service got lost or came too late, so the mail may arrive
// all the same. Any other error of Send means that it was not accepted.
type MailUnconfirmedError struct{ cause error }

func (err *MailUnconfirmedError) Error() string { return err.cause.Error() }
func (err *MailUnconfirmedError) Unwrap() error { return err.cause }

func generateMessageID(from string) (string, error) {
	_, domain, ok := strings.Cut(from, "@")
	if !ok {
		return "", fmt.Errorf("invalid SMTP account")
	}
	domain, _, _ = strings.Cut(domain, "@")
	return fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), GetRandomString(12), domain), nil
}

func (settings MailSettings) usesLoginAuth() bool {
	if settings.ForceAuthLogin {
		return true
	}
	return isOutlookServer(settings.Account) || slices.Contains(EmailLoginAuthServerList, settings.Server)
}

func (settings MailSettings) tlsConfig() *tls.Config {
	return &tls.Config{
		ServerName:         settings.Server,
		InsecureSkipVerify: settings.InsecureSkipVerify, // #nosec G402 -- admin-controlled SMTP compatibility option.
	}
}

// The binding requests wait for the mail and send two in a row, so two of them
// have to fit into the 60 seconds a web server in front of this one usually
// gives a request.
var (
	smtpConnectTimeout = 10 * time.Second
	smtpTimeout        = 25 * time.Second // for connecting and the whole conversation
)

func (settings MailSettings) newSMTPClient(addr string) (*smtp.Client, error) {
	deadline := time.Now().Add(smtpTimeout)
	conn, err := net.DialTimeout("tcp", addr, smtpConnectTimeout)
	if err != nil {
		return nil, err
	}
	// It holds for all that is sent and read on the connection, TLS included.
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if settings.SSL || (settings.Port == 465 && !settings.StartTLS) {
		conn = tls.Client(conn, settings.tlsConfig())
	}
	client, err := smtp.NewClient(conn, settings.Server)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	if settings.StartTLS && !settings.SSL {
		startTLSSupported, _ := client.Extension("STARTTLS")
		if !startTLSSupported {
			_ = client.Close()
			return nil, fmt.Errorf("SMTP server does not support STARTTLS")
		}
		if err := client.StartTLS(settings.tlsConfig()); err != nil {
			_ = client.Close()
			return nil, err
		}
	}
	return client, nil
}

// SendEmail sends with the settings in force.
func SendEmail(subject string, receiver string, content string) error {
	return CurrentMailSettings().Send(subject, receiver, content)
}

// Send returns nil once the mail service has accepted the mail. After a
// MailUnconfirmedError it may arrive all the same.
func (settings MailSettings) Send(subject string, receiver string, content string) error {
	// One selector controls delivery. Never fall back to a second provider:
	// a failed response does not prove that the first provider did not send.
	switch settings.Provider {
	case "resend":
		return sendResendEmail(settings.ResendAPIKey, settings.ResendFrom, settings.systemName, subject, receiver, content)
	case "", "smtp": // Preserve existing installations without a selector.
	default:
		return NewMessage("Email sending method must be SMTP or Resend")
	}
	from := cmp.Or(settings.From, settings.Account) // for compatibility
	id, err := generateMessageID(from)
	if err != nil {
		return err
	}
	if settings.Server == "" && settings.Account == "" {
		return NewMessage("SMTP server is not configured")
	}
	// Encodes a site name in Chinese and quotes one with a comma, which strict
	// mail servers refuse as they are.
	sender := (&netmail.Address{Name: settings.systemName, Address: from}).String()
	encodedSubject := fmt.Sprintf("=?UTF-8?B?%s?=", base64.StdEncoding.EncodeToString([]byte(subject)))
	mail := []byte(fmt.Sprintf("To: %s\r\n"+
		"From: %s\r\n"+
		"Subject: %s\r\n"+
		"Date: %s\r\n"+
		"Message-ID: %s\r\n"+ // 添加 Message-ID 头
		"MIME-Version: 1.0\r\n"+ // RFC 2045: without it some clients ignore Content-Type and show the HTML as text
		"Content-Type: text/html; charset=UTF-8\r\n\r\n%s\r\n",
		receiver, sender, encodedSubject, time.Now().Format(time.RFC1123Z), id, content))
	addr := fmt.Sprintf("%s:%d", settings.Server, settings.Port)
	client, err := settings.newSMTPClient(addr)
	if err != nil {
		return err
	}
	defer client.Close()
	if settings.Account != "" && settings.Token != "" {
		if err = client.Auth(&smtpAutoAuth{settings: settings}); err != nil {
			return err
		}
	}
	if err = client.Mail(from); err != nil {
		return err
	}
	for receiver := range strings.SplitSeq(receiver, ";") {
		if err = client.Rcpt(receiver); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	_, err = w.Write(mail)
	if err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		var refusal *textproto.Error
		if errors.As(err, &refusal) {
			return err
		}
		return &MailUnconfirmedError{cause: err}
	}
	// The server has accepted the mail; a failed goodbye does not undo that. An
	// error before it is returned and the mail never sent again from here: the
	// server may have it although its answer got lost.
	if err := client.Quit(); err != nil {
		SysLog(LogText("the SMTP server took the email to %s but did not end the conversation: %v", receiver, err))
	}
	return nil
}
