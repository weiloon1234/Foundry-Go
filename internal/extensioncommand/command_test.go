package extensioncommand

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/internal/extensionmaintenance"
)

func TestRunRescopePrintsConfirmedPageOnError(t *testing.T) {
	cause := errors.New("after-commit failure")
	confirmed := extensionmaintenance.RescopePage{
		Rows:      []extensionmaintenance.Stale{{Key: "old-key", Target: "new-key"}},
		Conflicts: []string{"conflict-key"},
	}

	for _, format := range []string{"text", "json"} {
		t.Run("apply_confirmed_"+format, func(t *testing.T) {
			opts, err := ParseMaintenance("metadata", []string{"metadata", "rescope", "--owner", "members", "--apply", "--format", format}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = RunRescope(t.Context(), opts, &out, func(context.Context, extensions.OwnerName, extensionmaintenance.Cursor, int, bool) (extensionmaintenance.RescopePage, error) {
				return confirmed, cause
			})
			if !errors.Is(err, cause) {
				t.Fatalf("RunRescope error = %v, want %v", err, cause)
			}
			if format == "text" {
				want := "old-key\tnew-key\nconflict-key\tconflict\n"
				if out.String() != want {
					t.Errorf("text output = %q, want %q", out.String(), want)
				}
			} else {
				var decoded struct {
					Applied   bool                         `json:"applied"`
					Rows      []extensionmaintenance.Stale `json:"rows"`
					Conflicts []string                     `json:"conflicts"`
				}
				if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || !decoded.Applied || len(decoded.Rows) != 1 || decoded.Rows[0] != confirmed.Rows[0] || len(decoded.Conflicts) != 1 {
					t.Errorf("json output = %q (err %v), want confirmed page", out.String(), err)
				}
			}
		})
	}

	t.Run("apply_empty_page_prints_nothing", func(t *testing.T) {
		opts, err := ParseMaintenance("metadata", []string{"metadata", "rescope", "--owner", "members", "--apply", "--format", "json"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = RunRescope(t.Context(), opts, &out, func(context.Context, extensions.OwnerName, extensionmaintenance.Cursor, int, bool) (extensionmaintenance.RescopePage, error) {
			return extensionmaintenance.RescopePage{}, cause
		})
		if !errors.Is(err, cause) {
			t.Fatalf("RunRescope error = %v, want %v", err, cause)
		}
		if out.Len() != 0 {
			t.Errorf("output on empty page error = %q, want empty", out.String())
		}
	})

	t.Run("dry_run_error_prints_nothing", func(t *testing.T) {
		opts, err := ParseMaintenance("metadata", []string{"metadata", "rescope", "--owner", "members", "--format", "json"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = RunRescope(t.Context(), opts, &out, func(context.Context, extensions.OwnerName, extensionmaintenance.Cursor, int, bool) (extensionmaintenance.RescopePage, error) {
			return confirmed, cause
		})
		if !errors.Is(err, cause) {
			t.Fatalf("RunRescope error = %v, want %v", err, cause)
		}
		if out.Len() != 0 {
			t.Errorf("output on dry-run error = %q, want empty", out.String())
		}
	})
}
