package s3

import (
	"net"
	"net/netip"
	"net/url"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/storageaddress"
	"github.com/weiloon1234/Foundry-Go/storage"
)

// Locate returns provider, bucket and namespaced object identity without provider I/O.
func (b *Backend) Locate(key storage.ObjectKey) (storage.ObjectAddress, error) {
	if b == nil || !b.prepared {
		return storage.ObjectAddress{}, safeerror.Owned(string(storage.Invalid), storage.Invalid)
	}
	full, err := b.object(key)
	if err != nil {
		return storage.ObjectAddress{}, err
	}
	// AWS general-purpose bucket names identify stores globally; ignoring a
	// custom endpoint is conservative for alternate endpoints of the same bucket.
	service := "aws-s3"
	if b.config.Provider == R2 || b.config.Provider == Compatible {
		endpoint, err := url.Parse(b.config.Endpoint)
		if err != nil {
			return storage.ObjectAddress{}, safeerror.Owned(string(storage.Invalid), storage.Invalid)
		}
		if b.config.Provider == R2 {
			account, _, _ := strings.Cut(strings.ToLower(endpoint.Hostname()), ".")
			service = "r2:" + account
		} else {
			service = "s3-compatible:" + compatibleEndpointIdentity(endpoint)
		}
	}
	return storage.NewObjectAddress(storageaddress.S3Store(b.config.Bucket, service), full)
}

// compatibleEndpointIdentity uses the scheme only to identify its default port.
// HTTP and HTTPS endpoints can refer to the same store.
func compatibleEndpointIdentity(endpoint *url.URL) string {
	host := endpoint.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() == "" {
			ip = ip.Unmap()
		}
		host = ip.String()
	} else {
		host = strings.TrimSuffix(strings.ToLower(host), ".")
	}
	port := endpoint.Port()
	if port != "" {
		port = strings.TrimLeft(port, "0")
		if port == "" {
			port = "0"
		}
	}
	if port != "" && !(endpoint.Scheme == "https" && port == "443" || endpoint.Scheme == "http" && port == "80") {
		return net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}
