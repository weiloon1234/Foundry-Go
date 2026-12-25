// Package jsonchanges changes the shape of a stored JSON document over several
// releases. Clip and ClipWithIdentity stand for one payload type before and after
// the change, and both models read the same table.
package jsonchanges

import (
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/value"
)

// doc-example:begin stored-clip
type Clip struct {
	Version string `json:"version"`
	Frames  int    `json:"frames"`
}

// doc-example:end stored-clip

// doc-example:begin changed-clip
type ClipWithIdentity struct {
	Version  string                 `json:"version"`
	Frames   int                    `json:"frames"`
	Identity value.Optional[string] `json:"identity,omitzero"`
}

// doc-example:end changed-clip

//foundry:model table=json_change_recordings var=Recordings key=ID identity=false
type Recording struct {
	ID   int
	Clip value.JSON[Clip]
}

//foundry:model table=json_change_recordings var=ChangedRecordings key=ID identity=false
type ChangedRecording struct {
	ID   int
	Clip value.JSON[ClipWithIdentity]
}

// doc-example:begin remove-clip-property

// RemoveClipFrames belongs to the release that drops the declaration. The
// release before it already writes every document without the property.
func RemoveClipFrames() migrate.Definition {
	return migrate.Definition{
		Key:     migrate.Key{Origin: "consumer.jsonchanges", ID: "202612250001_remove_clip_frames"},
		Version: "v0.1.0",
		SQL: []string{
			`UPDATE json_change_recordings SET clip = clip - 'frames' WHERE clip ? 'frames'`,
		},
	}
}

// doc-example:end remove-clip-property

// Definitions lists every migration of the package.
func Definitions() []migrate.Definition {
	return []migrate.Definition{RemoveClipFrames()}
}
