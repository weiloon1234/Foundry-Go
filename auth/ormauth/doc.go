// Package ormauth builds authentication declarations from a model's generated
// table, so lookups, issuance locks and password rehashing need no handwritten
// queries. Every read uses the primary pool: replica lag would accept an account
// that was just disabled, reset or revoked.
package ormauth
