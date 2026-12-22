package infrastructure

import (
	"github.com/weiloon1234/Foundry-Go/cloud/credentials"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/email/smtp"
	"github.com/weiloon1234/Foundry-Go/secret"
	"time"
)

// MailDriver selects an email transport implementation.
type MailDriver string

const (
	// LogMail simulates acceptance and logs only message counts and size, never recipients or bodies;
	// nothing is delivered.
	LogMail MailDriver = "log"
	// MemoryMail retains outbound messages in process memory for tests and development; once
	// MailerSettings.MemoryCapacity messages are held, further sends fail as transient. Nothing is delivered.
	MemoryMail MailDriver = "memory"
	// SMTPMail sends through the SMTP server configured in MailerSettings.SMTP.
	SMTPMail MailDriver = "smtp"
	// SESMail sends through Amazon SES in MailAPISettings.Region, using the credential source named by
	// MailAPISettings.Credentials.
	SESMail MailDriver = "ses"
	// ResendMail sends through the Resend HTTP API with MailAPISettings.Token.
	ResendMail MailDriver = "resend"
	// CloudflareMail sends through the Cloudflare email API with MailAPISettings.AccountID and Token.
	CloudflareMail MailDriver = "cloudflare"
	// PostmarkMail sends through the Postmark API with MailAPISettings.Token as the server token.
	PostmarkMail MailDriver = "postmark"
	// MailgunMail sends through the Mailgun API for MailAPISettings.Domain, with Token as the API key.
	MailgunMail MailDriver = "mailgun"
	// FailoverMail tries Transports in order; RoundRobinMail starts each send at
	// the next one. Both move on only after a known non-acceptance (Transient).
	FailoverMail MailDriver = "failover"
	// RoundRobinMail spreads sends over MailerSettings.Transports in turn and fails over through the others.
	RoundRobinMail MailDriver = "roundrobin"
	// PreviewMail logs the rendered message for local development; it
	// records private content and delivers nothing.
	PreviewMail MailDriver = "preview"
)

// SMTPSettings configures the SMTP transport. Auth selects plain, login or
// xoauth2 (the password is then the OAuth access token). LocalName overrides
// the EHLO name. MaxIdle > 0 reuses up to that many idle connections for
// IdleTimeout.
type SMTPSettings struct {
	// Address is the relay as host:port, required by the smtp driver.
	Address string
	// Security is smtp.STARTTLS (1, the default), smtp.TLS (2) or smtp.PlainLoopback (3); configuration input
	// takes the number. PlainLoopback accepts only a loopback host and no Username.
	Security smtp.Security
	// Username enables authentication; set it together with Password or leave both empty.
	Username string
	// Password authenticates Username; with the xoauth2 mechanism it is the access token.
	Password secret.String
	// Auth is the authentication mechanism; empty selects plain when Username is set, and any value without
	// Username is refused.
	Auth smtp.Mechanism
	// LocalName is the EHLO identity; empty uses the host name of this machine.
	LocalName string
	// Timeout bounds one send, positive and at most 10 minutes (default 30s).
	Timeout time.Duration
	// MaxIdle is how many authenticated connections are kept for reuse, from 0 (one connection per message) to 64
	// (default 2).
	MaxIdle int
	// IdleTimeout is how long an idle connection may be reused, at most one hour; zero means 30 seconds.
	IdleTimeout time.Duration
}

// MailAPISettings configures HTTP email providers and their credentials and provider-specific
// options.
type MailAPISettings struct {
	// Endpoint replaces the base URL of the provider; empty uses the provider address. It must be https, or http
	// on a loopback host.
	Endpoint string
	// Timeout bounds one API request, positive and at most 10 minutes (default 30s).
	Timeout time.Duration
	// Token is the API secret of resend, cloudflare, postmark (server token) and mailgun (API key); ses ignores
	// it.
	Token secret.String
	// AccountID is the 32-character hexadecimal Cloudflare account ID, required by cloudflare.
	AccountID string
	// Domain is the Mailgun sending domain, required by mailgun.
	Domain string
	// MessageStream selects a Postmark message stream; empty sends none.
	MessageStream string
	// Region is the AWS region of SES, required by ses.
	Region string
	// ConfigurationSet names an SES configuration set; empty sends none.
	ConfigurationSet string
	// Credentials names the credential source of ses, from Settings.Credentials or WithCredentials; empty means
	// the source named "default".
	Credentials credentials.Name
}

// MailerSettings keeps transport configuration separate from typed message data.
// From is required when enabling a mailer; defaults simulate acceptance through logs.
//
// Transports names 2 to 8 other configured mailers composed by the failover and
// roundrobin drivers. Each composition owns its own transport instances built
// from those mailers' settings; referenced mailers cannot themselves compose.
//
//foundry:config
type MailerSettings struct {
	// Driver selects a built-in transport or one registered with WithMailDriver; DefaultMailerSettings uses
	// LogMail.
	Driver MailDriver
	// Config holds the sender and the message limits of the mailer.
	Config email.Config
	// SMTP is read only by the smtp driver.
	SMTP SMTPSettings
	// API is read by the ses, resend, cloudflare, postmark and mailgun drivers.
	API MailAPISettings
	// MemoryCapacity is how many messages the memory driver holds, from 1 to 10000 (default 128).
	MemoryCapacity int
	// Transports lists the other mailers that failover and roundrobin send through, all distinct; other drivers
	// ignore it.
	Transports []email.MailerName `config:",json"`
}

// DefaultMailerSettings returns defaults for logging delivery, mailer budgets, SMTP, HTTP APIs,
// and memory capture.
func DefaultMailerSettings() MailerSettings {
	return MailerSettings{Driver: LogMail, Config: email.DefaultConfig(), SMTP: SMTPSettings{Security: smtp.STARTTLS, Timeout: email.DefaultConfig().Timeout, MaxIdle: 2, IdleTimeout: 30 * time.Second}, API: MailAPISettings{Timeout: email.DefaultHTTPConfig().Timeout}, MemoryCapacity: 128}
}

// Mailers maps mailer names to settings.
type Mailers map[email.MailerName]MailerSettings

// UnmarshalText decodes mailer settings, replacing the receiver only on success.
func (m *Mailers) UnmarshalText(data []byte) error {
	schema, err := MailerSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(email.MailerName) MailerSettings { return DefaultMailerSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// MailSettings configures named mailers and their default.
type MailSettings struct {
	// Default names the mailer that Services.Mailer returns; it must be a key of a non-empty Mailers.
	Default email.MailerName
	// Mailers holds the named mailers; an empty map disables email and leaves Services.Mailers nil.
	Mailers Mailers `config:",secret"`
}

// DefaultMailSettings returns mail settings selecting the default mailer name.
func DefaultMailSettings() MailSettings { return MailSettings{Default: "default"} }
