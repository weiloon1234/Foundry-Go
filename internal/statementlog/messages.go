// Package statementlog owns the statement detector's log records, shared by
// request, job and scheduled-run scopes.
package statementlog

// Repeated identifies a repeated statement shape record.
// Example: logger.Warn(statementlog.Repeated).
const Repeated = "repeated database statement shape"

// Incomplete identifies an incomplete statement observation record.
// Example: logger.Warn(statementlog.Incomplete).
const Incomplete = "database statement shape observation incomplete"
