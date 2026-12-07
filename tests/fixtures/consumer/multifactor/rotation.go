package multifactor

import (
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
)

// RotationCommand declares the operator command for this application's MFA binding.
func RotationCommand(factors *Factors) (cli.Declaration, error) {
	return application.MFACommand(factors)
}
