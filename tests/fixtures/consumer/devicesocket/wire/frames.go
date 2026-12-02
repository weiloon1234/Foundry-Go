// Package wire declares the two directions of a signed worker protocol.
package wire

//foundry:dto http=response
type Challenge struct {
	Connection string `json:"connection"`
	Challenge  string `json:"challenge"`
	Nonce      string `json:"nonce"`
}

//foundry:dto
type Proof struct {
	Challenge  string `json:"challenge"`
	Credential string `json:"credential"`
	Signature  string `json:"signature"`
}

//foundry:dto
type SignedBody struct {
	Challenge string `json:"challenge,omitempty"`
	Body      string `json:"body"`
	Signature string `json:"signature"`
}

//foundry:dto
type Accepted struct {
	Worker         string `json:"worker"`
	SessionExpires string `json:"session_expires"`
	LicenseExpires string `json:"license_expires"`
	Connection     string `json:"connection"`
}

//foundry:dto
type Ack struct {
	Signature string `json:"signature"`
}

//foundry:enum
type ErrorCode string

const (
	InvalidMessage         ErrorCode = "invalid_message"
	AuthFailed             ErrorCode = "auth_failed"
	InvalidReport          ErrorCode = "invalid_report"
	Superseded             ErrorCode = "superseded"
	SessionExpired         ErrorCode = "session_expired"
	ApprovalChanged        ErrorCode = "approval_changed"
	ChallengeConflict      ErrorCode = "challenge_conflict"
	TemporarilyUnavailable ErrorCode = "temporarily_unavailable"
)

//foundry:dto
type ErrorFrame struct {
	Code ErrorCode `json:"code"`
}

//foundry:dto
type WorkOrder struct {
	ID string `json:"id"`
}

//foundry:dto
type Receipt struct {
	ID        string `json:"id"`
	Signature string `json:"signature"`
}

//foundry:dto
type Revocation struct {
	Connection string `json:"connection"`
	Signature  string `json:"signature"`
}

//foundry:dto
type SampleRequest struct {
	Challenge string `json:"challenge"`
}

// doc-example:begin plain-directions

//foundry:union name=WorkerFrame discriminator=type
type WorkerVariants struct {
	Proof   Proof      `union:"auth.prove"`
	Report  SignedBody `union:"worker.report"`
	Result  SignedBody `union:"worker.result"`
	Receipt Receipt    `union:"work.receipt"`
}

//foundry:union name=CoordinatorFrame discriminator=type
type CoordinatorVariants struct {
	Challenge Challenge     `union:"auth.renew"`
	Accepted  Accepted      `union:"auth.ok"`
	Ack       Ack           `union:"worker.ack"`
	Request   SampleRequest `union:"sample.request"`
	Offer     WorkOrder     `union:"work.offer"`
	Confirm   Receipt       `union:"work.confirm"`
	Update    Revocation    `union:"authorization.update"`
	Result    Ack           `union:"result.ack"`
	Error     ErrorFrame    `union:"error"`
}

// doc-example:end plain-directions
