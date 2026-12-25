package outbox

import "github.com/weiloon1234/Foundry-Go/database/migrate"

const (
	// MigrationOrigin is the origin under which the outbox table migrations appear in the migration history.
	MigrationOrigin migrate.Origin = "foundry.outbox"
	// CreateMessages is the migration that creates the foundry_outbox table.
	CreateMessages migrate.ID = "000001_create_messages"
	// AddPublication is the migration that adds the publication state, attempt and schedule columns.
	AddPublication migrate.ID = "000002_add_publication"
	// AddClaimIndexes is the migration that indexes pending rows for claiming and published rows for pruning.
	// On a very large table, build the two indexes concurrently beforehand to avoid blocking writes.
	AddClaimIndexes migrate.ID = "000003_add_claim_indexes"
	// IndexFailedMessages is the migration that indexes failed rows for listing and requeueing, and drops the
	// index of the first migration on (kind, destination, created_at, id), which it replaces.
	// On a very large table, build the new index concurrently beforehand to avoid blocking writes.
	IndexFailedMessages migrate.ID = "000004_index_failed_messages"
	// Introduced is the framework release recorded as the Version of every outbox migration. It is part of their
	// historical identity, not the installed framework version.
	Introduced migrate.Version = "v0.1.0"
)

// Migrations returns owned historical definitions for the shared outbox table.
// Register them once with application/plugin definitions and run the ordinary
// migration command explicitly; a configured application with the outbox feature
// enabled registers them itself. Calling this function performs no I/O. The
// table follows the connection's selected schema, as ordinary model tables do;
// producers and the migration runner must use the same intended database/schema.
// Later delivery capabilities add new migrations without rewriting this history.
func Migrations() []migrate.Definition {
	return []migrate.Definition{{
		Key:     migrate.Key{Origin: MigrationOrigin, ID: CreateMessages},
		Version: Introduced,
		SQL: []string{
			`CREATE TABLE foundry_outbox (
id uuid PRIMARY KEY,
kind text NOT NULL CHECK (octet_length(kind) BETWEEN 1 AND 128),
destination text NOT NULL CHECK (octet_length(destination) BETWEEN 1 AND 128),
name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 128),
version bigint NOT NULL CHECK (version BETWEEN 1 AND 4294967295),
payload jsonb NOT NULL,
origin jsonb NOT NULL,
created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP
)`,
			`CREATE INDEX foundry_outbox_order ON foundry_outbox (kind, destination, created_at, id)`,
		},
	}, {
		Key: migrate.Key{Origin: MigrationOrigin, ID: AddPublication}, Version: Introduced,
		SQL: []string{
			`ALTER TABLE foundry_outbox
ADD COLUMN publish_state text NOT NULL DEFAULT 'pending' CHECK (publish_state IN ('pending','published','failed')),
ADD COLUMN publish_attempts bigint NOT NULL DEFAULT 0 CHECK (publish_attempts BETWEEN 0 AND 4294967295),
ADD COLUMN publish_after timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
ADD COLUMN published_at timestamptz NULL,
ADD COLUMN publish_reason text NOT NULL DEFAULT '' CHECK (publish_reason IN ('','transient','permanent','attempt_limit'))`,
			`CREATE INDEX foundry_outbox_publication ON foundry_outbox (kind, destination, publish_after, created_at, id) WHERE publish_state = 'pending'`,
		},
	}, {
		// The pending index serves the multi-route claim ordered by creation;
		// the published index serves bounded retention pruning. IF NOT EXISTS
		// lets operators of a very large existing table build both with CREATE
		// INDEX CONCURRENTLY beforehand instead of holding a write lock here.
		Key: migrate.Key{Origin: MigrationOrigin, ID: AddClaimIndexes}, Version: Introduced,
		SQL: []string{
			`CREATE INDEX IF NOT EXISTS foundry_outbox_pending_claim ON foundry_outbox (created_at, id) WHERE publish_state = 'pending'`,
			`CREATE INDEX IF NOT EXISTS foundry_outbox_published_prune ON foundry_outbox (published_at, id) WHERE publish_state = 'published'`,
		},
	}, {
		// One transaction, so that a failure leaves nothing to reconcile. The drop comes
		// first: it needs the stronger lock, and taking it after the weaker one could
		// deadlock with a publisher that has read its rows and is about to update them.
		// A concurrent build beforehand that failed leaves an index that no query can use.
		Key: migrate.Key{Origin: MigrationOrigin, ID: IndexFailedMessages}, Version: Introduced,
		SQL: []string{
			`DO $$ BEGIN
IF EXISTS (SELECT FROM pg_catalog.pg_index WHERE indexrelid = to_regclass('foundry_outbox_order') AND indrelid = to_regclass('foundry_outbox')) THEN
DROP INDEX foundry_outbox_order;
END IF;
IF EXISTS (SELECT FROM pg_catalog.pg_index WHERE indexrelid = to_regclass('foundry_outbox_failed') AND indrelid = to_regclass('foundry_outbox') AND NOT indisvalid) THEN
DROP INDEX foundry_outbox_failed;
END IF;
END $$`,
			`CREATE INDEX IF NOT EXISTS foundry_outbox_failed ON foundry_outbox (created_at, id) WHERE publish_state = 'failed'`,
		},
	}}
}
