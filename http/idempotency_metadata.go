package http

import (
	stdhttp "net/http"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/httpheader"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// IdempotencyKeyHeader is the request header that carries the client submission key; an idempotent route requires
// exactly one value. VerifyWebhook overwrites it with a key derived from the verified delivery.
const IdempotencyKeyHeader HeaderName = httpheader.IdempotencyKey

const (
	idempotencyFingerprintV1 = "prepared-path-query-body-v1"
	idempotencyFingerprintV2 = "prepared-path-query-headers-body-v2"
)

const maxIdempotencyRetry = 5 * time.Minute

// IdempotencyInfo is the replay policy used by the handler and generated client.
// Retention is a minimum: a completed outcome keeps replaying after it until
// automatic or explicit pruning removes it.
type IdempotencyInfo struct {
	// Operation is the stable operation name from the endpoint's idempotency.Definition.
	Operation idempotency.OperationID `json:"operation"`
	// Version is the definition version. A key already used under another version can run the operation again.
	Version uint32 `json:"version"`
	// Header is the request header the client sends the key in, always IdempotencyKeyHeader.
	Header HeaderName `json:"header"`
	// MinKeyBytes is the shortest accepted key in bytes, always idempotency.MinKeyBytes.
	MinKeyBytes int `json:"min_key_bytes"`
	// MaxKeyBytes is the longest accepted key in bytes, taken from the store's Config.MaxKeyBytes.
	MaxKeyBytes int `json:"max_key_bytes"`
	// KeyPattern is the regular expression a whole key must match, covering both characters and length.
	KeyPattern string `json:"key_pattern"`
	// Fingerprint names the input parts compared between submissions: prepared path, query and body, plus declared
	// request headers when the endpoint has them.
	Fingerprint string `json:"fingerprint"`
	// SuccessOnly is always true: only successful outcomes are stored, so a failed request can run again with its key.
	SuccessOnly bool `json:"success_only"`
	// DuplicateWaitMilliseconds is how long the server waits for an uncommitted duplicate before answering in progress.
	DuplicateWaitMilliseconds int64 `json:"duplicate_wait_ms"`
	// RetentionSeconds is the minimum time a completed outcome is kept for replay, in whole seconds.
	RetentionSeconds int64 `json:"retention_seconds"`
	// ApplicationHeaders lists the response headers that may be stored and replayed when the endpoint uses
	// IdempotentHeaders, not the ones a given response carries. It is empty otherwise.
	ApplicationHeaders []HeaderName `json:"application_headers"`
}

func idempotencyInfo(d idempotency.Definition, c idempotency.Config, headers bool) IdempotencyInfo {
	i := IdempotencyInfo{Operation: d.ID, Version: d.Version, Header: IdempotencyKeyHeader, MinKeyBytes: idempotency.MinKeyBytes, MaxKeyBytes: c.MaxKeyBytes, KeyPattern: idempotencyKeyPattern(c.MaxKeyBytes), Fingerprint: idempotencyFingerprintV1, SuccessOnly: true, DuplicateWaitMilliseconds: c.DuplicateWait.Milliseconds(), RetentionSeconds: int64(c.Retention / time.Second), ApplicationHeaders: []HeaderName{}}
	if headers {
		i.ApplicationHeaders = slices.Clone(replayHeaderNames)
	}
	return i
}
func idempotencyKeyPattern(maximum int) string { return idempotency.KeyPattern(maximum) }

// Validate checks exported idempotency metadata against supported key, fingerprint,
// replay-header, wait and retention policies.
func (i IdempotencyInfo) Validate() error {
	if (idempotency.Definition{ID: i.Operation, Version: i.Version}).Validate() != nil || i.Header != IdempotencyKeyHeader || i.MinKeyBytes != idempotency.MinKeyBytes || i.MaxKeyBytes < i.MinKeyBytes || i.MaxKeyBytes > idempotency.MaxKeyBytes || i.KeyPattern != idempotencyKeyPattern(i.MaxKeyBytes) || (i.Fingerprint != idempotencyFingerprintV1 && i.Fingerprint != idempotencyFingerprintV2) || !i.SuccessOnly || i.DuplicateWaitMilliseconds < 1 || i.DuplicateWaitMilliseconds > int64(maxIdempotencyRetry/time.Millisecond) || i.RetentionSeconds < 3600 || i.RetentionSeconds > int64(365*24*time.Hour/time.Second) {
		return safeerror.NewFault(fault.Invalid, "invalid HTTP idempotency policy")
	}
	if len(i.ApplicationHeaders) != 0 && !slices.Equal(i.ApplicationHeaders, replayHeaderNames) {
		return safeerror.NewFault(fault.Invalid, "invalid replay header policy")
	}
	return nil
}
func (i *IdempotencyInfo) clone() *IdempotencyInfo {
	if i == nil {
		return nil
	}
	c := *i
	c.ApplicationHeaders = slices.Clone(i.ApplicationHeaders)
	return &c
}

type idempotencyKeyContext struct{}

func requestIdempotencyKey(r *stdhttp.Request, maximum int, strict *strictResponse) (idempotency.Key, error) {
	values := r.Header.Values(string(IdempotencyKeyHeader))
	if len(values) != 1 || len(values[0]) > maximum {
		if strict != nil {
			return idempotency.Key{}, certifiedFailure(strict, idempotency.BadKey, nil, 0)
		}
		return idempotency.Key{}, IdempotencyBadKey
	}
	key, err := idempotency.ParseKey(values[0])
	if err != nil {
		if strict != nil {
			return idempotency.Key{}, certifiedFailure(strict, idempotency.BadKey, err, 0)
		}
		return idempotency.Key{}, IdempotencyBadKey.WithCause(err)
	}
	return key, nil
}
