package routecontract

import (
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Refused names the route whose declaration is refused, by method, path and ID.
// Declarations wrap each other, so an error that starts with this route stays as it is,
// and so does that of an empty declaration.
func Refused(method, path, id string, err error) error {
	if err == nil {
		return nil
	}
	name := strings.TrimSpace(method + " " + path)
	if id != "" {
		name += " (" + id + ")"
	}
	if name == "" {
		return err
	}
	// An error whose text is not the framework's is named with "failed" and no text.
	if message, _ := safeerror.Text(err); message == name+" failed" || strings.HasPrefix(message, name+": ") {
		return err
	}
	return safeerror.Prefix(name, err)
}
