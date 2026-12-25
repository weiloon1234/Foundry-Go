package modelguide

import (
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/model"
)

//foundry:model table=widgets key=ID var=Widgets
type Widget struct {
	ID model.ID[Widget]
}

func WidgetTables() []orm.CheckedTable { return []orm.CheckedTable{Widgets} }
