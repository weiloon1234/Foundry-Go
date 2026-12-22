package invalid

import (
	"foundry.test/consumer/passwords"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/ormauth"
)

func bad() {
	var _ auth.PasswordModel[passwords.Account, int] = ormauth.PasswordModel(nil, passwords.AccountRecords.Table, passwords.AccountRecords.Email, passwords.AccountRecords.Digest)
}
