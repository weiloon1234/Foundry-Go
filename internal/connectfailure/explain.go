// Package connectfailure explains why a connection to PostgreSQL or Redis could
// not be made. The PostgreSQL adapter and the assembly of the configured
// services share it, so an operator reads one text for one cause.
package connectfailure

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"strings"
	"syscall"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/redisreply"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlstate"
)

// NoTLS is the failure of a server that refused to use TLS, for which the
// PostgreSQL driver has no type.
type NoTLS struct{ Cause error }

// Error returns a fixed text.
func (*NoTLS) Error() string { return "the server does not offer TLS" }

// Unwrap returns the driver's error.
func (e *NoTLS) Unwrap() error { return e.Cause }

// AtStart makes a connection that fails at start name its setting, the cause and
// what to check. The error keeps its codes, and one that nothing explains stays
// as it is.
func AtStart(connection string, err error) error {
	reason := Explain(err)
	if reason == "" {
		return err
	}
	// Only a database connection has two endpoints, and its operation names the failed one.
	endpoint := ""
	for _, attribute := range safeerror.Attributes(err) {
		if role, ok := strings.CutPrefix(attribute.Value, "start "); ok && attribute.Key == "database_operation" {
			endpoint = "." + role
		}
	}
	return safeerror.Owned(connection+endpoint+": "+reason, err)
}

// Explain says why a connection could not be made and what to check, or nothing
// when the cause is unknown. It reads only the types of the errors, the SQLSTATE
// and the code at the start of a Redis reply. The text is always one of this
// package: that of a server or a driver can name users and addresses.
//
// The names in a text are those of the connection's own settings, such as host.
func Explain(err error) string {
	var text, fallback string
	failed := callback.Isolated("explain connection failure", func() error {
		errorgraph.Walk(err, func(current error) bool {
			if text = specific(current); text != "" {
				return false
			}
			if fallback == "" {
				fallback = general(current)
			}
			return true
		})
		return nil
	})
	if failed != nil {
		return ""
	}
	if text == "" {
		return fallback
	}
	return text
}

func specific(err error) string {
	if _, ok := errorgraph.AsShallow[*NoTLS](err); ok {
		return `the server does not offer TLS; turn TLS on in the server, or set tls to "disable" when the connection stays on this machine`
	}
	if state, ok := errorgraph.AsShallow[interface {
		error
		SQLState() string
	}](err); ok {
		if text := refusedSession(state.SQLState()); text != "" {
			return text
		}
	}
	if reply, ok := errorgraph.AsShallow[interface {
		error
		RedisError()
	}](err); ok {
		if refusal, known := redisreply.Find(reply.Error()); known {
			return refusal.Advice
		}
	}
	if _, ok := errorgraph.AsShallow[*net.DNSError](err); ok {
		return "the host name cannot be resolved; check host"
	}
	if number, ok := errorgraph.AsShallow[syscall.Errno](err); ok {
		switch number {
		case syscall.ECONNREFUSED:
			return "connection refused; check host and port, and that the server is running"
		case syscall.EHOSTUNREACH, syscall.ENETUNREACH:
			return "no route to the server; check host and the network"
		}
	}
	if certificate, ok := errorgraph.AsShallow[x509.CertificateInvalidError](err); ok && certificate.Reason == x509.Expired {
		return "the certificate of the server has expired or is not valid yet; renew it, and check the clock of this machine"
	}
	if _, ok := errorgraph.AsShallow[x509.HostnameError](err); ok {
		return "the certificate of the server is for another name; set host to the name in the certificate"
	}
	if _, ok := errorgraph.AsShallow[x509.UnknownAuthorityError](err); ok {
		return "this machine does not trust the authority that signed the certificate of the server; install the certificate of that authority"
	}
	if _, ok := errorgraph.AsShallow[tls.RecordHeaderError](err); ok {
		return `the server does not speak TLS on this port; check port, or set tls to "disable" when the connection stays on this machine`
	}
	return ""
}

// general recognizes what a more exact cause below it can also carry.
func general(err error) string {
	if _, ok := errorgraph.AsShallow[*tls.CertificateVerificationError](err); ok {
		return "the certificate of the server was not accepted; check the certificate"
	}
	if timeout, ok := errorgraph.AsShallow[net.Error](err); ok && timeout.Timeout() || errorgraph.Matches(err, context.DeadlineExceeded) {
		return "the server did not answer in time; check host, port and tls (a server without TLS can leave a TLS connection unanswered), and a firewall between the machines"
	}
	for _, lost := range [...]error{io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.EPIPE} {
		if errorgraph.Matches(err, lost) {
			return "the server closed the connection; check host, port and tls, and the log of the server"
		}
	}
	return ""
}

func refusedSession(state string) string {
	condition := sqlstate.Condition(state)
	if condition == "" {
		return ""
	}
	var advice string
	switch state {
	case "28P01":
		advice = "the server refused the login; check user and password"
	case "28000":
		advice = "the server refused the login; check user, password and tls, and pg_hba.conf of the server"
	case "3D000":
		advice = "the database does not exist; check database, or create it"
	case "42501":
		advice = "the user may not use this database; check user and database"
	case "53300":
		advice = "the server has no free connection slot; check max_connections of the server"
	case "57P03":
		advice = "the server is starting or stopping; try again in a moment"
	default:
		return "the server reported SQLSTATE " + state + " " + condition
	}
	return strings.Replace(advice, ";", " (SQLSTATE "+state+");", 1)
}
