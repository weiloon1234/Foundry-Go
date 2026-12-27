package app

import (
	"bufio"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A function that calls a method by a name that the linker cannot read makes it keep every
// exported method of every type, which is about a quarter of an application's program. The
// linker marks such a function in the graph that -dumpdep prints.
func TestProgramKeepsOnlyUsedMethods(t *testing.T) {
	command := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(t.TempDir(), "artisan"), "-ldflags=-dumpdep", "../../cmd/artisan")
	graph, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	links, callers, messages := 0, map[string]bool{}, ""
	for lines := bufio.NewReader(graph); err == nil; {
		var line string
		if line, err = lines.ReadString('\n'); strings.Contains(line, " -> ") {
			links++
			if before, _, found := strings.Cut(line, " <ReflectMethod>"); found {
				symbols := strings.Split(before, " -> ")
				callers[symbols[len(symbols)-1]] = true
			}
		} else if len(messages) < 4<<10 {
			messages += line
		}
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("build: %v\n%s", err, messages)
	}
	if !errors.Is(err, io.EOF) || links == 0 {
		t.Fatalf("the linker printed no graph: %v\n%s", err, messages)
	}
	for caller := range callers {
		t.Errorf("%s calls a method by a name that is not a constant", caller)
	}
}
