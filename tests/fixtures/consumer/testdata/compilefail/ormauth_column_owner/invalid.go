package invalid

import (
	"foundry.test/consumer/models"
	"foundry.test/consumer/passwords"
	"github.com/weiloon1234/Foundry-Go/auth/ormauth"
)

func bad() {
	_ = ormauth.PasswordModel(nil, passwords.AccountRecords.Table, models.Users.Email, passwords.AccountRecords.Digest)
}
