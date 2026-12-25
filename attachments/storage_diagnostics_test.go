package attachments

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/storage"
)

func TestAttachmentStorageDiagnosticsSurviveCallbacks(t *testing.T) {
	for _, mode := range []string{"read limit", "stream integrity", "applied cleanup"} {
		for _, exit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/goexit=%t", mode, exit), func(t *testing.T) {
				cause := &privateAttachmentError{exit: exit}
				var original error
				code, operation, outcome := storage.LimitExceeded, storage.OpenOperation, storage.NotApplicable
				switch mode {
				case "read limit":
					_, original = readBytes(t.Context(), nil, Attachment[struct{}, int]{}, 0)
				case "stream integrity":
					reader := &verifiedReader{body: io.NopCloser(strings.NewReader("")), digest: sha256.New(), remaining: 1}
					_, original = reader.Read(make([]byte, 1))
					code = storage.IntegrityFailed
				case "applied cleanup":
					code, operation, outcome = storage.IntegrityFailed, storage.PutOperation, storage.Applied
					original = storageFailure(code, operation, outcome, cause)
				}
				joined := joinFailures(original, cause)
				err := callback.Isolated("attachment operation", func() error { return joined })
				want := "attachment operation: " + string(code) + ": " + string(operation) + "\nattachment operation failed"
				var detail *storage.Error
				var retained *privateAttachmentError
				if err == nil || err.Error() != want || !errors.Is(err, original) || !errors.Is(err, cause) || !errors.Is(err, code) || !errors.As(err, &detail) || detail.Operation() != operation || detail.Outcome() != outcome || !errors.As(err, &retained) || retained != cause {
					t.Fatal("attachment storage diagnostic lost identity, classification or outcome")
				}
				*detail = *storage.Failure(storage.Code("private mutation"), storage.Operation("private operation"), storage.Unknown, cause)
				if fmt.Sprintf("%v %+v %#v", err, err, err) != want+" "+want+" "+want || cause.calls.Load() != 0 {
					t.Fatal("attachment storage diagnostic formatted a private error")
				}
			})
		}
	}
}

// A caller that knows the size copies exactly that many bytes and never asks for EOF.
func TestVerifiedReaderHoldsBackTheLastBytesOfADamagedObject(t *testing.T) {
	const content = "complete object"
	for _, test := range []struct {
		stored     string
		copy, next error
	}{
		{content, nil, io.EOF},
		{"complete objecT", storage.IntegrityFailed, storage.IntegrityFailed},
		{"complete", storage.IntegrityFailed, storage.IntegrityFailed},
		{content + "!", nil, storage.IntegrityFailed},
	} {
		reader := &verifiedReader{body: io.NopCloser(strings.NewReader(test.stored)), digest: sha256.New(), expected: sha256.Sum256([]byte(content)), remaining: int64(len(content))}
		copied, err := io.CopyN(io.Discard, reader, int64(len(content)))
		if !errors.Is(err, test.copy) || (copied == int64(len(content))) != (test.copy == nil) {
			t.Errorf("%q: copied %d bytes: %v", test.stored, copied, err)
		}
		if n, err := reader.Read(make([]byte, 8)); n != 0 || !errors.Is(err, test.next) {
			t.Errorf("%q: the next read returned %d bytes and %v", test.stored, n, err)
		}
	}
}
