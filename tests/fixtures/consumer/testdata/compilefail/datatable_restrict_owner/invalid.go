package invalid

import (
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/datatable"
)

func bad(spec datatable.Spec[models.User, struct{}, auth.Guard[models.User]], read auth.Capability[models.Group]) {
	_ = datatable.Restrict(spec, read)
}
