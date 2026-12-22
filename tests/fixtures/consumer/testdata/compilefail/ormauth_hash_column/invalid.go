package invalid

import (
	"foundry.test/consumer/passwords"
	"github.com/weiloon1234/Foundry-Go/auth/ormauth"
)

func bad() {
	_ = ormauth.PasswordModel(nil, passwords.AccountRecords.Table, passwords.AccountRecords.Email, passwords.AccountRecords.Email)
}
