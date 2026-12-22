package http

import (
	"encoding/json"
	"fmt"
	"mime"
	"strings"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/internal/filename"
)

const (
	maxDescribedIssues = 8
	maxDescribedText   = 200
)

// errorEnvelope reads the framework's public failure document. Detailed errors
// add members, so unknown ones are ignored.
func errorEnvelope(response httpclient.Response) (foundryhttp.ErrorResponse, bool) {
	var envelope foundryhttp.ErrorResponse
	if json.Unmarshal(response.Bytes(), &envelope) != nil || envelope.Code == "" || envelope.Status != response.Status() {
		return foundryhttp.ErrorResponse{}, false
	}
	return envelope, true
}

// describeResponse explains an unexpected response from public data only.
// Server-provided text is quoted and bounded.
func describeResponse(response httpclient.Response) string {
	envelope, ok := errorEnvelope(response)
	if !ok {
		media := "none"
		if header := response.Headers().Get("Content-Type"); header != "" {
			media = "unrecognized"
			if parsed, _, err := mime.ParseMediaType(header); err == nil {
				media = filename.Truncate(parsed, maxDescribedText)
			}
		}
		return fmt.Sprintf("body of %d bytes, media type %s", len(response.Bytes()), media)
	}
	quoted := func(text string) string { return fmt.Sprintf("%q", filename.Truncate(text, maxDescribedText)) }
	var out strings.Builder
	out.WriteString("error_code " + quoted(string(envelope.Code)))
	if envelope.RequestID != "" {
		out.WriteString(", request_id " + quoted(string(envelope.RequestID)))
	}
	for i, issue := range envelope.Issues {
		if i == maxDescribedIssues {
			fmt.Fprintf(&out, "; %d more issues", len(envelope.Issues)-i)
			break
		}
		fmt.Fprintf(&out, "; issue %s %s", quoted(issue.Path), quoted(string(issue.Code)))
		if issue.Message != "" {
			out.WriteString(" " + quoted(issue.Message))
		}
	}
	if envelope.IssuesTruncated {
		out.WriteString("; issues truncated by the server")
	}
	return out.String()
}
