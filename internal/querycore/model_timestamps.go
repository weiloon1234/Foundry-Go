package querycore

type TimestampColumns struct {
	// Created is the column that model inserts fill with the write time when the caller assigns none.
	Created string
	// Updated is the column that model inserts, updates, soft deletes and restores set to the write time,
	// replacing any value the caller assigned.
	Updated string
}
