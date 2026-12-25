package http

import (
	"errors"
	"log/slog"
	"net"
	stdhttp "net/http"
	"os"
	"syscall"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestRunNamesTheAddressThatIsInUse(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	config := DefaultServerConfig()
	config.Address = taken.Addr().String()
	server, err := Prepare(stdhttp.NotFoundHandler(), config, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	err = server.Run(t.Context())
	want := "internal: HTTP listener could not start on " + config.Address + ": the address is already in use; stop the other process or change http.server.address (realtime.http.address for a separate realtime listener)"
	if err == nil || err.Error() != want || !errors.Is(err, fault.Internal) || !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("got  %v\nwant %s", err, want)
	}
}

func TestListenReasonNamesTheAddressAndOnlyKnownCauses(t *testing.T) {
	const address = "192.0.2.1:80"
	for _, test := range []struct {
		cause error
		want  string
	}{
		{os.NewSyscallError("bind", syscall.EACCES), ": the process may not use this port; change "},
		{os.NewSyscallError("bind", syscall.EADDRNOTAVAIL), ": this machine does not have the address; change "},
		{&net.DNSError{Err: "private-value", Name: "private-value", IsNotFound: true}, ": the host name cannot be resolved; change "},
		{errors.New("private-value"), "; check "},
	} {
		want := " on " + address + test.want + "http.server.address (realtime.http.address for a separate realtime listener)"
		if got := listenReason(address, &net.OpError{Op: "listen", Err: test.cause}); got != want {
			t.Fatalf("got  %q\nwant %q", got, want)
		}
	}
}
