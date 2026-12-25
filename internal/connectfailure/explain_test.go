package connectfailure

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const canary = "private-value"

type sessionError string

func (e sessionError) Error() string    { return canary }
func (e sessionError) SQLState() string { return string(e) }

type replyError string

func (e replyError) Error() string { return string(e) }
func (replyError) RedisError()     {}

type panickingError struct{}

func (panickingError) Error() string { panic(canary) }
func (panickingError) RedisError()   {}

func dial(cause error) error {
	return fmt.Errorf("%s: %w", canary, &net.OpError{Op: "dial", Net: "tcp", Err: cause})
}

func TestExplainTellsTheCausesApart(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"stopped server", dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), "connection refused"},
		{"unknown host", dial(&net.DNSError{Err: canary, Name: canary, IsNotFound: true}), "the host name cannot be resolved"},
		{"slow name server", dial(&net.DNSError{Err: canary, Name: canary, IsTimeout: true}), "the host name cannot be resolved"},
		{"no route", dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), "no route to the server"},
		{"timeout", errors.Join(errors.New(canary), context.DeadlineExceeded), "the server did not answer in time"},
		{"refused address behind a timeout", errors.Join(context.DeadlineExceeded, dial(syscall.ECONNREFUSED)), "connection refused"},
		{"closed connection", safeerror.Wrap("start failed", io.ErrUnexpectedEOF), "the server closed the connection"},
		{"expired certificate", &tls.CertificateVerificationError{Err: x509.CertificateInvalidError{Reason: x509.Expired}}, "the certificate of the server has expired"},
		{"other name", &tls.CertificateVerificationError{Err: x509.HostnameError{Certificate: &x509.Certificate{}, Host: canary}}, "the certificate of the server is for another name"},
		{"unknown authority", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, "this machine does not trust the authority"},
		{"other certificate failure", &tls.CertificateVerificationError{Err: errors.New(canary)}, "the certificate of the server was not accepted"},
		{"plain server", tls.RecordHeaderError{Msg: canary}, "the server does not speak TLS on this port"},
		{"PostgreSQL without TLS", &NoTLS{errors.New(canary)}, "the server does not offer TLS"},
		{"PostgreSQL password", sessionError("28P01"), "the server refused the login (SQLSTATE 28P01); check user and password"},
		{"PostgreSQL role or pg_hba.conf", sessionError("28000"), "the server refused the login (SQLSTATE 28000); check user, password and tls"},
		{"PostgreSQL database", sessionError("3D000"), "the database does not exist (SQLSTATE 3D000); check database"},
		{"other SQLSTATE", sessionError("42P01"), "the server reported SQLSTATE 42P01 undefined_table"},
		{"Redis password", replyError("WRONGPASS " + canary), "the server refused the login; check user and password"},
		{"Redis without a password", replyError("NOAUTH " + canary), "the server refused the login; check user and password"},
		{"Redis user without a password", replyError("ERR AUTH <password> called without any password " + canary), "the server has no password for this user"},
		{"Redis database number", replyError("ERR DB index is out of range"), "the server has no database with this number"},
		{"Redis without free memory", replyError("OOM " + canary), "the server has no free memory"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := Explain(test.err)
			if !strings.HasPrefix(got, test.want) || strings.Contains(got, canary) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
	for name, err := range map[string]error{"nil": nil, "unknown": errors.New(canary), "unpublished SQLSTATE": sessionError(canary), "unknown reply": replyError("ERR " + canary), "panic": panickingError{}} {
		if got := Explain(err); got != "" {
			t.Fatalf("%s: got %q, want no explanation", name, got)
		}
	}
}
