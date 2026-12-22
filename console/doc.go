// Package console is the application console: serving, workers, schedules,
// migrations, seeding, maintenance, client contracts, local setup and the pinned
// development tool, assembled from an application's typed declaration.
//
// An application declares its settings type and hooks in an [Application],
// adds its own commands with [Standalone], [Configured] and [Database], and runs
// [Main]. Arguments are parsed before configuration is loaded or a resource is
// acquired, and every registration is explicit.
package console
