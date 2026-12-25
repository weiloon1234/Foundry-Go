package consumer

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

// doc-example:begin model-id-user
type User struct{ ID model.ID[User] }

// doc-example:end model-id-user

// doc-example:begin allocate-model-id
func NewUser(now time.Time) (User, error) {
	id, err := model.NewIDAt[User](now)
	if err != nil {
		return User{}, err
	}
	return User{ID: id}, nil
}

// doc-example:end allocate-model-id

// doc-example:begin convert-optional-nullable
// Contact leaves out an unknown phone number instead of sending null.
type Contact struct {
	Phone value.Optional[string] `json:"phone,omitzero"`
}

func NewContact(storedPhone value.Nullable[string]) Contact {
	return Contact{Phone: value.ToOptional(storedPhone)}
}

// doc-example:end convert-optional-nullable
