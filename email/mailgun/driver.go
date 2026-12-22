// Package mailgun submits multipart messages through Mailgun's v3 API.
package mailgun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/emaildiag"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/email/internal/httptransport"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// Config configures Mailgun HTTP transport, API credentials, and sending domain.
type Config struct {
	// HTTP sets the endpoint, request timeout and transport. The default endpoint is the US region; set
	// https://api.eu.mailgun.net for an EU domain.
	HTTP email.HTTPConfig
	// APIKey is the Mailgun API key, sent as the basic authentication password; New requires visible ASCII
	// without spaces.
	APIKey secret.String
	// Domain is the Mailgun sending domain: at most 253 ASCII letters, digits, hyphens and dots.
	Domain string
}

// Format writes a fixed label without exposing Mailgun configuration.
func (Config) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("Mailgun configuration")) }

// Driver submits email through the Mailgun API.
type Driver struct {
	client *httptransport.Client
	token  secret.String
	domain string
}

// New validates Mailgun credentials and domain and creates its HTTP client.
func New(config Config) (*Driver, error) {
	if !httptransport.Token(config.APIKey.Reveal()) || config.Domain == "" || len(config.Domain) > 253 {
		return nil, emaildiag.Failure(email.Construction)
	}
	for _, c := range config.Domain {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return nil, emaildiag.Failure(email.Construction)
		}
	}
	c, err := httptransport.New(config.HTTP, "https://api.mailgun.net")
	if err != nil {
		return nil, err
	}
	return &Driver{client: c, token: config.APIKey, domain: config.Domain}, nil
}

// Close closes the driver's HTTP client; a nil driver is harmless.
func (d *Driver) Close() {
	if d != nil {
		d.client.Close()
	}
}

// Format writes a fixed label without exposing driver credentials.
func (Driver) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("Mailgun driver")) }

// StructuredSubmission reports that this provider API sends native fields, so
// the mailer skips MIME rendering.
func (*Driver) StructuredSubmission() bool { return true }

// Send submits a multipart message to Mailgun, returning an ambiguous failure if acceptance lacks
// a message identifier.
func (d *Driver) Send(ctx context.Context, out email.Outbound) (email.Receipt, error) {
	if d == nil || d.client == nil || out.Validate() != nil {
		return email.Receipt{}, emaildiag.Failure(email.Construction)
	}
	m := out.Message()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fields := [][2]string{{"from", m.From().Header()}, {"subject", m.Subject()}}
	if m.TextBody() != "" {
		fields = append(fields, [2]string{"text", m.TextBody()})
	}
	if m.HTMLBody() != "" {
		fields = append(fields, [2]string{"html", m.HTMLBody()})
	}
	for _, group := range []struct {
		name      string
		addresses []email.Address
	}{{"to", m.To()}, {"cc", m.CC()}, {"bcc", m.BCC()}} {
		for _, a := range group.addresses {
			fields = append(fields, [2]string{group.name, a.Header()})
		}
	}
	if reply := m.ReplyAddresses(); len(reply) > 0 {
		fields = append(fields, [2]string{"h:Reply-To", strings.Join(httptransport.Strings(reply), ",")})
	}
	headers := m.Headers()
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fields = append(fields, [2]string{"h:" + k, headers[k]})
	}
	headerBytes := 0
	for _, field := range fields {
		if strings.HasPrefix(field[0], "h:") {
			headerBytes += len(field[0]) + len(field[1])
		}
	}
	if headerBytes > 16<<10 {
		return email.Receipt{}, emaildiag.Failure(email.Construction)
	}
	for _, field := range fields {
		if mw.WriteField(field[0], field[1]) != nil {
			return email.Receipt{}, emaildiag.Failure(email.Construction)
		}
	}
	for _, a := range out.Attachments() {
		ref := a.Reference()
		field, filename := "attachment", ref.Filename
		// Mailgun identifies inline objects by their multipart filename.
		if ref.ContentID != "" {
			field, filename = "inline", ref.ContentID
		}
		header := textproto.MIMEHeader{"Content-Disposition": {mime.FormatMediaType("form-data", map[string]string{"name": field, "filename": filename})}, "Content-Type": {string(ref.ContentType)}}
		part, err := mw.CreatePart(header)
		if err != nil {
			return email.Receipt{}, emaildiag.Failure(email.Construction)
		}
		if _, err = part.Write(a.Bytes()); err != nil {
			return email.Receipt{}, emaildiag.Failure(email.Construction)
		}
	}
	if mw.Close() != nil || body.Len() > httptransport.MaxRequestBytes {
		return email.Receipt{}, emaildiag.Failure(email.Construction)
	}
	r, err := d.client.Request(ctx, "/v3/"+url.PathEscape(d.domain)+"/messages", mw.FormDataContentType(), body.Bytes())
	if err != nil {
		return email.Receipt{}, err
	}
	r.SetBasicAuth("api", d.token.Reveal())
	status, data, err := d.client.Do(r)
	if err != nil {
		return email.Receipt{}, err
	}
	if err := httptransport.Status(status); err != nil {
		return email.Receipt{}, err
	}
	var result struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(data, &result) != nil || result.ID == "" {
		return email.Receipt{}, emaildiag.Failure(email.Ambiguous)
	}
	receipt := email.Receipt{MessageID: result.ID}
	return receipt, receipt.Validate()
}
