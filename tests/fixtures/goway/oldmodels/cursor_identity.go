// Package oldmodels holds the model type of the cursor identity fixture.
// Cursor fingerprints include the Go package path and model type name, so the
// recorded cursor tokens stay valid only while oldmodels.User keeps both.
// This package must contain no generated code or query declarations.
package oldmodels

import (
	"foundry.test/goway/models"
	"github.com/weiloon1234/Foundry-Go/database/relation"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// User has the stored fields and unloaded relation slots of models.User. Enum
// codecs come from the models package; only User's own identity is separate.
type User struct {
	ID           model.ID[User]
	Email        string `foundry:"column=email_address"`
	Age          int
	Nickname     value.Nullable[string]
	Status       models.Status
	Level        models.Level
	Birthday     value.Nullable[temporal.Date]
	IntroducerID value.Nullable[model.ID[User]]
	Introducer   relation.One[User]
	Orders       relation.Many[models.Order]
}
