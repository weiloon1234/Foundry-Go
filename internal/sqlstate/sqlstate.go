// Package sqlstate names the error conditions that PostgreSQL publishes.
package sqlstate

// Condition returns the name of a published error condition, such as "duplicate_table" for 42P07, and "" for every
// other text. A function or a trigger can raise any five characters, so only a state with a condition may be shown in
// a message, a log or a report.
func Condition(state string) string { return conditions[state] }
