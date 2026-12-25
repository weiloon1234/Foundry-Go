//go:build darwin || linux

package attachments

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
)

func startAttachmentModule(t *testing.T, f attachmentFixture, config Config, logger *slog.Logger) {
	t.Helper()
	key := foundation.NewKey[*Manager]("test.attachments")
	module := Module("test.attachments", key, nil, func(foundation.Resolver) (*Manager, error) {
		return New(Dependencies{Store: f.Store, Disks: f.registry, Image: f.image, Locales: f.locales}, config, testSingle.Registration())
	})
	app, err := foundation.NewBuilder(foundation.WithLogger(logger)).Register(module).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Several processes of one application share the temporary directory. The start of
// one removes the copies of killed processes, and never the copy of a running upload.
func TestPostgresModuleRemovesTemporaryCopiesOfEndedProcesses(t *testing.T) {
	collection := Define(extensiontest.Members, "large-temporary", largePolicy())
	f := openAttachments(t, collection.Registration())
	directory := t.TempDir()
	f.manager.config.TempDirectory = directory
	abandoned := filepath.Join(directory, "foundry-upload-killed")
	if err := os.Mkdir(abandoned, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"owner", "part-left"} {
		if err := os.WriteFile(filepath.Join(abandoned, name), []byte("left"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	source := recoveryReadFunc(func([]byte) (int, error) {
		close(entered)
		<-resume
		return 0, io.ErrUnexpectedEOF
	})
	go func() {
		_, err := collection.Prepare(t.Context(), f.manager, member(t, 1), Upload{Source: source})
		done <- err
	}()
	<-entered
	config := DefaultConfig()
	config.TempDirectory = directory
	startAttachmentModule(t, f, config, slog.New(slog.DiscardHandler))
	left, err := filepath.Glob(filepath.Join(directory, "*"))
	if err != nil || len(left) != 1 || left[0] == abandoned {
		t.Fatal("start did not remove exactly the copy of the ended process", left, err)
	}
	release()
	if err := <-done; !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("interrupted upload lost its error", err)
	}
	stored, err := collection.Prepare(t.Context(), f.manager, member(t, 1), uploadText("complete"))
	if err != nil || journal(t, f, stored.Operation()).State != string(Stored) {
		t.Fatal("start disturbed later uploads", err)
	}
	assertSpoolEmpty(t, directory)
}

func TestPostgresModuleStartsWithoutItsTemporaryDirectory(t *testing.T) {
	f := openAttachments(t)
	config := DefaultConfig()
	config.TempDirectory = filepath.Join(t.TempDir(), "private-name")
	var output bytes.Buffer
	startAttachmentModule(t, f, config, slog.New(slog.NewJSONHandler(&output, nil)))
	if text := output.String(); strings.Count(text, "temporary attachment files of an ended process were not removed") != 1 || strings.Contains(text, "private-name") {
		t.Fatal("failed cleanup was not reported safely", text)
	}
}
