package logging

import (
	"path/filepath"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// SyslogFacility selects the syslog facility for a syslog sink.
type SyslogFacility string

const (
	// FacilityUser is the syslog user facility; an empty Facility also selects it.
	FacilityUser SyslogFacility = "user"
	// FacilityDaemon is the syslog facility for system daemons.
	FacilityDaemon SyslogFacility = "daemon"
	// FacilityLocal0 sends records as local0, a facility left for the daemon's own routing rules.
	FacilityLocal0 SyslogFacility = "local0"
	// FacilityLocal1 sends records as local1, a facility left for the daemon's own routing rules.
	FacilityLocal1 SyslogFacility = "local1"
	// FacilityLocal2 sends records as local2, a facility left for the daemon's own routing rules.
	FacilityLocal2 SyslogFacility = "local2"
	// FacilityLocal3 sends records as local3, a facility left for the daemon's own routing rules.
	FacilityLocal3 SyslogFacility = "local3"
	// FacilityLocal4 sends records as local4, a facility left for the daemon's own routing rules.
	FacilityLocal4 SyslogFacility = "local4"
	// FacilityLocal5 sends records as local5, a facility left for the daemon's own routing rules.
	FacilityLocal5 SyslogFacility = "local5"
	// FacilityLocal6 sends records as local6, a facility left for the daemon's own routing rules.
	FacilityLocal6 SyslogFacility = "local6"
	// FacilityLocal7 sends records as local7, a facility left for the daemon's own routing rules.
	FacilityLocal7 SyslogFacility = "local7"
)

// SyslogConfig selects the daemon for the syslog driver. Network and Address
// are both empty for the platform's local daemon, or select "udp"/"tcp" with a
// host:port or "unix"/"unixgram" with an absolute socket path. Tag defaults to
// the process name; Facility defaults to user. Record severity follows the
// record level: debug, info, warning or err.
type SyslogConfig struct {
	// Network is empty for the local daemon, or "udp", "tcp", "unix" or "unixgram". Other values are refused.
	Network string
	// Address is host:port (at most 256 bytes) for udp and tcp, or an absolute socket path for unix and unixgram. It
	// must be empty when Network is empty.
	Address string
	// Tag names the program in each message: at most 48 letters, digits, '.', '_' or '-'. Empty uses os.Args[0].
	Tag string
	// Facility is the syslog facility of every record; empty means FacilityUser.
	Facility SyslogFacility
}

// Validate checks the syslog network, address, tag, and facility.
func (c SyslogConfig) Validate() error {
	switch c.Network {
	case "":
		if c.Address != "" {
			return safeerror.NewFault(fault.Invalid, "syslog address requires a network")
		}
	case "udp", "tcp":
		if c.Address == "" || len(c.Address) > 256 || strings.IndexFunc(c.Address, invalidSyslogRune) >= 0 {
			return safeerror.NewFault(fault.Invalid, "syslog network address must be a bounded host:port")
		}
	case "unix", "unixgram":
		if !filepath.IsAbs(c.Address) || len(c.Address) > 1024 || strings.ContainsRune(c.Address, 0) {
			return safeerror.NewFault(fault.Invalid, "syslog socket requires an absolute path")
		}
	default:
		return safeerror.NewFault(fault.Invalid, "unsupported syslog network")
	}
	if len(c.Tag) > 48 || strings.IndexFunc(c.Tag, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.')
	}) >= 0 {
		return safeerror.NewFault(fault.Invalid, "syslog tag must be at most 48 letters, digits, '.', '_' or '-'")
	}
	switch c.Facility {
	case "", FacilityUser, FacilityDaemon, FacilityLocal0, FacilityLocal1, FacilityLocal2, FacilityLocal3, FacilityLocal4, FacilityLocal5, FacilityLocal6, FacilityLocal7:
		return nil
	default:
		return safeerror.NewFault(fault.Invalid, "unsupported syslog facility")
	}
}

func invalidSyslogRune(r rune) bool { return r <= ' ' || r == 0x7f }
