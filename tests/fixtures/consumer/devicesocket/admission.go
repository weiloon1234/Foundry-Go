package devicesocket

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type CredentialID string
type ChallengeID string
type ProofSignature []byte

func (s *ProofSignature) UnmarshalText(text []byte) error {
	b, err := decodeSignedBytes(string(text))
	if err != nil || len(b) == 0 {
		return errors.New("invalid signature encoding")
	}
	*s = b
	return nil
}

func (s ProofSignature) MarshalText() ([]byte, error) {
	return []byte(base64.RawURLEncoding.EncodeToString(s)), nil
}

type WorkerHeaders struct {
	Credential CredentialID
	Challenge  ChallengeID
	Signature  ProofSignature
}

type WorkerIdentity struct {
	Worker                         WorkerID
	Credential                     CredentialID
	Connection                     string
	Approval                       uint64
	SessionExpires, LicenseExpires time.Time
}

// doc-example:begin plain-headers
func credentialHeader() h.QueryParameter[WorkerHeaders] {
	return h.HeaderParam("X-Worker-Credential", h.StringQuery[CredentialID](), func(v *WorkerHeaders) *CredentialID { return &v.Credential })
}

func WorkerHeaderFields() h.Query[WorkerHeaders] {
	return h.DefineQuery(
		credentialHeader(),
		h.HeaderParam("X-Worker-Challenge", h.StringQuery[ChallengeID](), func(v *WorkerHeaders) *ChallengeID { return &v.Challenge }),
		h.HeaderParam("X-Worker-Signature", h.TextQuery[ProofSignature, *ProofSignature](), func(v *WorkerHeaders) *ProofSignature { return &v.Signature }),
	)
}

// doc-example:end plain-headers

type failures struct{ badProof, revoked, conflict, quota h.ErrorDeclaration }

func workerFailures() failures {
	return failures{
		h.DefineError("worker_bad_proof", 401, "Invalid worker proof."),
		h.DefineError("worker_revoked", 403, "Worker approval expired or revoked."),
		h.DefineError("worker_challenge_conflict", 409, "Challenge expired or already used."),
		h.DefineError("worker_quota", 429, "Worker attempt quota exceeded."),
	}
}

type challengeRecord struct {
	wire.Challenge
	public   *ecdsa.PublicKey
	row      *enrollment
	approval uint64
	expires  time.Time
}

func (w *Workers) issue(credential CredentialID) (wire.Challenge, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var zero wire.Challenge
	r := w.credentials[credential]
	if r == nil {
		return zero, w.failures.badProof
	}
	now := time.Now()
	if !r.allowed || !now.Before(r.Expires) {
		return zero, w.failures.revoked
	}
	for id, record := range w.challenges {
		if !now.Before(record.expires) {
			delete(w.challenges, id)
		}
	}
	if len(w.challenges) >= 256 {
		return zero, w.failures.quota
	}
	c := wire.Challenge{Connection: token(), Challenge: token(), Nonce: token()}
	w.challenges[ChallengeID(c.Challenge)] = challengeRecord{Challenge: c, public: r.ConnectKey, row: r, approval: r.revision, expires: now.Add(10 * time.Second)}
	return c, nil
}

func (w *Workers) lookup(in WorkerHeaders) (challengeRecord, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var zero challengeRecord
	r := w.credentials[in.Credential]
	if r == nil {
		return zero, w.failures.badProof
	}
	now := time.Now()
	if !now.Before(r.window) {
		r.window, r.attempts = now.Add(time.Minute), 0
	}
	if r.attempts >= 32 {
		return zero, w.failures.quota
	}
	r.attempts++
	if !r.allowed || !now.Before(r.Expires) {
		return zero, w.failures.revoked
	}
	record, ok := w.challenges[in.Challenge]
	if !ok || !now.Before(record.expires) {
		return zero, w.failures.conflict
	}
	if record.row != r {
		return zero, w.failures.badProof
	}
	return record, nil
}

func (w *Workers) consume(in WorkerHeaders, record challengeRecord) (WorkerIdentity, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	var zero WorkerIdentity
	r := w.credentials[in.Credential]
	if r != record.row || r.ConnectKey != record.public || !r.allowed || r.revision != record.approval || !now.Before(r.Expires) {
		return zero, w.failures.revoked
	}
	if current, ok := w.challenges[in.Challenge]; !ok || current != record || !now.Before(record.expires) {
		return zero, w.failures.conflict
	}
	delete(w.challenges, in.Challenge)
	return WorkerIdentity{
		Worker: r.Worker, Credential: r.Credential, Connection: record.Connection, Approval: r.revision,
		SessionExpires: earlier(now.Add(15*time.Minute), r.Expires), LicenseExpires: r.Expires,
	}, nil
}

// Admit verifies the signed HTTP request before consuming its single-use challenge.
func (w *Workers) Admit(ctx context.Context, in WorkerHeaders) (WorkerIdentity, error) {
	// doc-example:begin plain-proof
	record, err := w.lookup(in)
	if err != nil {
		return WorkerIdentity{}, err
	}
	digest := sha256.Sum256([]byte(strings.Join([]string{"worker/connect", record.Connection, record.Challenge.Challenge, string(in.Credential), record.Nonce}, "\n")))
	if !ecdsa.VerifyASN1(record.public, digest[:], in.Signature) {
		return WorkerIdentity{}, w.failures.badProof
	}
	if err := ctx.Err(); err != nil {
		return WorkerIdentity{}, h.Unavailable.WithCause(err)
	}
	return w.consume(in, record)
	// doc-example:end plain-proof
}

func (w *Workers) admission() h.PlainAdmission[WorkerHeaders, WorkerIdentity] {
	return h.PlainAdmission[WorkerHeaders, WorkerIdentity]{Headers: WorkerHeaderFields(), Admit: w.Admit, HeaderRules: []validation.Rule[WorkerHeaders]{
		validation.Rules(validation.DefineField("X-Worker-Credential", func(v WorkerHeaders) CredentialID { return v.Credential }), validation.NonBlank[CredentialID]()),
		validation.Rules(validation.DefineField("X-Worker-Challenge", func(v WorkerHeaders) ChallengeID { return v.Challenge }), validation.NonBlank[ChallengeID]()),
	}}
}

type challengeRequest struct{ Credential CredentialID }

func (w *Workers) challengeRoute(options ...h.RouteOption) h.RouteRegistration {
	r := h.DefineRoute(h.RouteSpec{ID: "workers.challenge", Method: h.POST, Access: h.Public}, h.StaticPath("/workers/challenge"), options...)
	q := h.DefineQuery(h.QueryParam("credential", h.StringQuery[CredentialID](), func(v *challengeRequest) *CredentialID { return &v.Credential }))
	ep := h.DefineEndpoint(r, q, h.EmptyBody(), h.JSONResponse(200, wire.ChallengeJSON()), h.Errors(w.failures.badProof, w.failures.revoked, w.failures.quota))
	return ep.Handle(func(_ context.Context, in h.Input[h.NoPath, challengeRequest, h.NoBody]) (wire.Challenge, error) {
		return w.issue(in.Query.Credential)
	})
}
