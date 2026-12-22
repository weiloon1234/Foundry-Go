// Package redis provides opt-in Redis acceptance helpers. Passing tests remove
// only their own registered key prefixes after application shutdown. Failed or
// panicking tests retain them, as does FOUNDRY_TEST_KEEP_REDIS_KEYS=1. No helper
// flushes a shared store. Callers must use unique test-owned namespaces.
package redis

import (
	"net"
	"os"
	"strconv"
	"testing"

	"github.com/weiloon1234/Foundry-Go/redis"
	"github.com/weiloon1234/Foundry-Go/secret"
)

const (
	// AddressVariable names the environment variable holding the isolated test Redis endpoint as
	// host:port, reached without TLS. Config skips the test when it is empty, unless RequiredVariable is "1".
	AddressVariable = "FOUNDRY_TEST_REDIS_ADDR"
	// RequiredVariable names the environment variable that, set to "1", makes Config fail the test
	// instead of skipping it when AddressVariable is empty.
	RequiredVariable = "FOUNDRY_TEST_REDIS_REQUIRED"
	// UserVariable names the environment variable holding the optional Redis user of the test endpoint.
	UserVariable = "FOUNDRY_TEST_REDIS_USER"
	// PasswordVariable names the environment variable holding the optional password of the test
	// endpoint. A password without a user authenticates Redis's default user.
	PasswordVariable = "FOUNDRY_TEST_REDIS_PASSWORD"
)

// Config reads the explicitly opted-in plaintext endpoint (host:port) over the
// default client limits, plus the optional UserVariable and PasswordVariable
// credentials. Each is read independently: a password alone authenticates
// Redis's default user, and the client refuses another user without a
// password. The password is kept in a secret-bearing field and is
// never logged. Ordinary test runs skip without the address; the required
// acceptance command fails if it is missing.
func Config(t testing.TB) redis.Config {
	t.Helper()
	address := os.Getenv(AddressVariable)
	if address == "" {
		if os.Getenv(RequiredVariable) == "1" {
			t.Fatal("required Redis acceptance endpoint is missing")
		}
		t.Skip("Redis acceptance is opt-in; set " + AddressVariable + " to an isolated test Redis endpoint, or set " + RequiredVariable + "=1 to fail instead of skipping")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal("invalid Redis test endpoint")
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		t.Fatal("invalid Redis test port")
	}
	c := redis.DefaultConfig()
	c.Host, c.Port, c.TLS = host, uint16(number), redis.DisableTLS
	c.User, c.Password = os.Getenv(UserVariable), secret.New(os.Getenv(PasswordVariable))
	return c
}
