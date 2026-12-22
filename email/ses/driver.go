// Package ses submits MIME through SES SendRawEmail using the existing AWS SDK
// credential and SigV4 interfaces. It does not install a second AWS client stack.
package ses

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/emaildiag"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/email/internal/httptransport"
)

// Config configures SES HTTP transport, region, credentials, and configuration set.
type Config struct {
	// HTTP sets the endpoint, request timeout and transport; an empty endpoint selects the SES address of
	// Region.
	HTTP email.HTTPConfig
	// Region is the AWS region that signs and receives requests, for example us-east-1. It is required.
	Region string
	// Credentials signs each send and is required; WithCredentials adapts a framework provider. A retrieval
	// error is Transient; an empty access key or secret is Construction.
	Credentials aws.CredentialsProvider
	// ConfigurationSet names an SES configuration set, at most 64 letters, digits, hyphens or underscores;
	// empty sends none.
	ConfigurationSet string
}

// Format writes a fixed label without exposing SES configuration.
func (Config) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("SES configuration")) }

// Driver submits signed raw email through Amazon SES.
type Driver struct {
	client                   *httptransport.Client
	region, configurationSet string
	credentials              aws.CredentialsProvider
	signer                   *v4.Signer
}

var regionPattern = regexp.MustCompile(`^[a-z]{2}(?:-[a-z]+)+-[0-9]+$`)

// New validates SES region, credentials, and configuration set and creates its HTTP client.
func New(config Config) (*Driver, error) {
	if !regionPattern.MatchString(config.Region) || len(config.Region) > 64 || config.Credentials == nil || len(config.ConfigurationSet) > 64 {
		return nil, emaildiag.Failure(email.Construction)
	}
	for _, c := range config.ConfigurationSet {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return nil, emaildiag.Failure(email.Construction)
		}
	}
	suffix := "amazonaws.com"
	if strings.HasPrefix(config.Region, "cn-") {
		suffix += ".cn"
	}
	c, err := httptransport.New(config.HTTP, "https://email."+config.Region+"."+suffix)
	if err != nil {
		return nil, err
	}
	return &Driver{client: c, region: config.Region, configurationSet: config.ConfigurationSet, credentials: config.Credentials, signer: v4.NewSigner()}, nil
}

// Close closes the driver's HTTP client; a nil driver is harmless.
func (d *Driver) Close() {
	if d != nil {
		d.client.Close()
	}
}

// Format writes a fixed label without exposing driver credentials.
func (Driver) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("SES driver")) }

// Send submits a signed raw email to SES, enforcing a 10 MiB outbound limit and preserving
// uncertain acceptance as an ambiguous failure.
func (d *Driver) Send(ctx context.Context, out email.Outbound) (email.Receipt, error) {
	if d == nil || d.client == nil || out.Validate() != nil || out.Size() > 10<<20 || ctx == nil {
		return email.Receipt{}, emaildiag.Failure(email.Construction)
	}
	if ctx.Err() != nil {
		return email.Receipt{}, emaildiag.Failure(email.Transient)
	}
	m := out.Message()
	values := url.Values{"Action": {"SendRawEmail"}, "Version": {"2010-12-01"}, "Source": {m.From().Mailbox()}, "RawMessage.Data": {base64.StdEncoding.EncodeToString(out.MIME())}}
	for i, a := range m.EnvelopeRecipients() {
		values.Set("Destinations.member."+strconv.Itoa(i+1), a.Mailbox())
	}
	if d.configurationSet != "" {
		values.Set("ConfigurationSetName", d.configurationSet)
	}
	data := []byte(values.Encode())
	r, err := d.client.Request(ctx, "/", "application/x-www-form-urlencoded", data)
	if err != nil {
		return email.Receipt{}, err
	}
	r.Header.Set("Accept", "application/xml")
	credentials, err := d.credentials.Retrieve(ctx)
	if err != nil {
		return email.Receipt{}, emaildiag.Failure(email.Transient)
	}
	if credentials.AccessKeyID == "" || credentials.SecretAccessKey == "" {
		return email.Receipt{}, emaildiag.Failure(email.Construction)
	}
	hash := sha256.Sum256(data)
	if d.signer.SignHTTP(ctx, credentials, r, hex.EncodeToString(hash[:]), "ses", d.region, time.Now().UTC()) != nil {
		return email.Receipt{}, emaildiag.Failure(email.Construction)
	}
	status, data, err := d.client.Do(r)
	if err != nil {
		return email.Receipt{}, err
	}
	var failure struct {
		Code string `xml:"Error>Code"`
	}
	if status < 200 || status >= 300 {
		if xml.Unmarshal(data, &failure) == nil {
			switch failure.Code {
			case "Throttling", "ThrottlingException", "ServiceUnavailable":
				return email.Receipt{}, emaildiag.Failure(email.Transient)
			case "MessageRejected", "MailFromDomainNotVerifiedException", "ConfigurationSetDoesNotExistException", "AccountSendingPausedException", "ConfigurationSetSendingPausedException":
				return email.Receipt{}, emaildiag.Failure(email.Permanent)
			}
		}
		return email.Receipt{}, httptransport.Status(status)
	}
	var result struct {
		ID string `xml:"SendRawEmailResult>MessageId"`
	}
	if xml.Unmarshal(data, &result) != nil || result.ID == "" {
		return email.Receipt{}, emaildiag.Failure(email.Ambiguous)
	}
	receipt := email.Receipt{MessageID: result.ID}
	return receipt, receipt.Validate()
}
