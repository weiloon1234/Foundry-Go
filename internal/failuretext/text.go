package failuretext

import (
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/filename"
)

// maxBytes bounds the error text of one log record.
const maxBytes = 4 << 10

// Text joins the distinct messages of an error chain for one failure log record.
// Call it only with a grant. Error methods are application code, so they run
// isolated and each panic is contained.
func Text(err error) string {
	const unavailable = "(error text unavailable)"
	var out strings.Builder
	add := func(text string) {
		if text == "" || strings.Contains(out.String(), text) {
			return
		}
		if out.Len() > 0 {
			text = " | " + text
		}
		out.WriteString(filename.Truncate(text, maxBytes-out.Len()))
	}
	complete := false
	if failed := callback.Isolated("failure text", func() error {
		complete = errorgraph.Walk(err, func(current error) bool {
			if callback.Invoke("failure text", func() error { add(current.Error()); return nil }) != nil {
				add(unavailable)
			}
			return out.Len() < maxBytes
		})
		return nil
	}); failed != nil || !complete {
		add(unavailable)
	}
	return out.String()
}
