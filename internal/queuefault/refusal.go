// Package queuefault lets a job queue adapter and the outbox publisher agree on a
// refusal that comes from the queue rather than from the message it was given.
package queuefault

import (
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ErrRefused is the cause a queue adapter retains on such a refusal. Its usual
// reason is stored queue state that cannot accept work, which an operator can
// repair, so a later attempt with the same message can succeed.
var ErrRefused = safeerror.Sentinel(fault.Invalid, "job queue refused the operation")
