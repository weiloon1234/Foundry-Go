// Package redisreply owns what the refusals of a Redis server mean for its operator. The Redis adapter
// names the cause of a failed operation with them, and a connection that fails at start says what to check.
package redisreply

import "strings"

// Refusal is one reply of a server that is up but cannot work.
type Refusal struct {
	start string
	// Cause is the text of a failed operation.
	Cause string
	// Advice says what to check when the server refuses a connection at start. Its names are those of the
	// connection's own settings.
	Advice string
	// Passing reports that the refusal can end without a change of the configuration.
	Passing bool
}

const (
	login      = "the server refused the login; check user and password"
	permission = "the user lacks a permission; check the access rules of the server"
)

// Only the fixed start of a reply is compared: the rest can name users, keys and values and is never printed.
var refusals = [...]Refusal{
	{start: "OOM ", Cause: "Redis has no free memory (maxmemory)", Advice: "the server has no free memory; check maxmemory of the server"},
	{start: "MISCONF ", Cause: "Redis refuses writes because it cannot save to disk", Advice: "the server refuses writes because it cannot save to disk; check its log"},
	{start: "NOPERM ", Cause: "the Redis user lacks a permission", Advice: permission},
	// The same refusal of a command inside a script has no code of its own.
	{start: "ERR ACL failure in script: ", Cause: "the Redis user lacks a permission", Advice: permission},
	{start: "NOAUTH ", Cause: "Redis requires credentials", Advice: login},
	{start: "WRONGPASS ", Cause: "Redis refused the credentials", Advice: login},
	{start: "ERR AUTH ", Cause: "Redis has no password for the user", Advice: "the server has no password for this user; check user and password"},
	{start: "ERR DB index", Cause: "Redis has no database with this number", Advice: "the server has no database with this number; check database"},
	{start: "READONLY ", Cause: "Redis is read-only", Advice: "the server is read-only; check host, which may name a replica"},
	{start: "ERR max number of clients", Cause: "Redis has no free client slot", Advice: "the server has no free client slot; check maxclients of the server", Passing: true},
	{start: "LOADING ", Cause: "Redis is still loading its data", Advice: "the server is still loading its data; try again in a moment", Passing: true},
}

// Find returns the known refusal of a reply, or false.
func Find(reply string) (Refusal, bool) {
	for _, refusal := range refusals {
		if strings.HasPrefix(reply, refusal.start) {
			return refusal, true
		}
	}
	return Refusal{}, false
}
