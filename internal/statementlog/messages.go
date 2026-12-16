// Package statementlog owns HTTP statement detector record messages.
package statementlog

// Repeated identifies a repeated statement shape record.
// Example: logger.Warn(statementlog.Repeated).
const Repeated = "repeated database statement shape"

// Incomplete identifies an incomplete statement observation record.
// Example: logger.Warn(statementlog.Incomplete).
const Incomplete = "database statement shape observation incomplete"
