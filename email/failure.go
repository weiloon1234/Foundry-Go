package email

import (
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/emaildiag"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
)

// Kind describes whether a failed submission is safe to retry. Only Transient
// means known non-acceptance with a potentially recoverable cause.
type Kind string

const (
	// Construction reports invalid input, configuration or preparation (template, attachment, size limit), or a
	// refused Prepared notice. Nothing was submitted, and JobHandler does not retry it.
	Construction Kind = emaildiag.Construction
	// Permanent reports a definite rejection by the provider or server, or a server setup the driver cannot use
	// (such as no STARTTLS or a certificate that fails verification). Do not retry the message unchanged.
	Permanent Kind = emaildiag.Permanent
	// Transient reports that the message was not accepted and the cause may pass, such as throttling, a full or
	// closing mailer or a failed connection. It is safe to retry.
	Transient Kind = emaildiag.Transient
	// Ambiguous reports that the provider may have accepted the message. Check with the provider before sending
	// again.
	Ambiguous Kind = emaildiag.Ambiguous
)

// Error returns the failure kind's string value.
func (k Kind) Error() string { return string(k) }

// Classification inspects extension errors inside callback isolation. Unknown
// errors, incomplete error graphs, panic and Goexit fail conservatively;
// underlying text is never exposed. Custom error methods must return.
func Classification(err error) Kind {
	if err == nil {
		return ""
	}
	result := Ambiguous
	if failed := callback.Isolated("classify email failure", func() error {
		kinds := [...]Kind{Ambiguous, Permanent, Construction, Transient}
		best := len(kinds)
		complete := errorgraph.Walk(err, func(current error) bool {
			for i, kind := range kinds[:best] {
				if errorgraph.Matches(current, kind) {
					best, result = i, kind
					break
				}
			}
			return best != 0
		})
		if !complete {
			result = Ambiguous
		}
		return nil
	}); failed != nil {
		return Ambiguous
	}
	return result
}
