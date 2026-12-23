package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The probes use independent server sessions and read-only consumer source.
// Cap concurrent sessions so editor acceptance stays bounded on smaller hosts;
// Go test's -parallel option can impose a lower limit without skipping probes.
const realGoplsConcurrency = 4

// A session loads the consumer's workspace first, so several probes share one.
const realGoplsSessionProbes = 5

var realGoplsSlots = make(chan struct{}, realGoplsConcurrency)

func parallelRealGopls(t *testing.T) {
	t.Helper()
	t.Parallel()
	select {
	case realGoplsSlots <- struct{}{}:
		t.Cleanup(func() { <-realGoplsSlots })
	case <-t.Context().Done():
		t.Fatal("editor probe canceled while waiting for a server slot")
	}
}

// editorExpression selects one expression in the consumer's source.
type editorExpression struct {
	name, file, prefix, symbol string
	// insert replaces the symbol's trailing source for the inspection only.
	insert string
}

// inspectRealGopls completes, hovers and resolves every probe's expression and passes the
// three results to check. Only sessions run in parallel: probes of one session that waited
// for it in parallel subtests would hold the places that other sessions need.
func inspectRealGopls[P any](t *testing.T, executable, workspace string, probes []P, locate func(P) editorExpression, check func(*testing.T, P, []Result)) {
	t.Helper()
	operations := []string{"complete", "hover", "definition"}
	for start := 0; start < len(probes); start += realGoplsSessionProbes {
		session := probes[start:min(start+realGoplsSessionProbes, len(probes))]
		t.Run(fmt.Sprintf("session-%d", start/realGoplsSessionProbes+1), func(t *testing.T) {
			parallelRealGopls(t)
			var options []Options
			for _, probe := range session {
				target := locate(probe)
				path := filepath.Join(workspace, target.file)
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				source := string(data)
				position := strings.Index(source, target.prefix+target.symbol)
				if position < 0 {
					t.Fatalf("probe %s: consumer inspection expression was removed", target.name)
				}
				for _, operation := range operations {
					offset := position + len(target.prefix)
					if operation != "complete" && target.insert == "" {
						offset++
					}
					options = append(options, Options{
						Workspace: workspace,
						Insert:    target.insert,
						File:      path,
						Operation: operation,
						Gopls:     executable,
						Line:      strings.Count(source[:offset], "\n") + 1,
						Column:    offset - strings.LastIndexByte(source[:offset], '\n'),
					})
				}
			}
			results, batchErr, sourceErr := inspectConsumerEditorBatch(options, func() ([]Result, error) {
				return retryEditorChunk(t, t.Context(), func() ([]Result, bool, error, error) {
					return inspectBatchProgress(t.Context(), options, 45*time.Second, executable, []string{"serve"}, shutdownGrace)
				})
			})
			if sourceErr != nil {
				t.Error(sourceErr)
			}
			// The batch stops at its first failed operation; probes before it have their results.
			for index, probe := range session {
				t.Run(locate(probe).name, func(t *testing.T) {
					end := (index + 1) * len(operations)
					if len(results) < end {
						t.Fatalf("incomplete editor session: got %d results, need %d: %v", len(results), end, batchErr)
					}
					check(t, probe, results[end-len(operations):end])
				})
			}
			if batchErr != nil && !t.Failed() {
				t.Fatalf("editor session failed after its last result: %v", batchErr)
			}
		})
	}
}
