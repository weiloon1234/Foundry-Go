package jsonchanges

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

func document[T any](t *testing.T, input T) value.JSON[T] {
	t.Helper()
	stored, err := value.NewJSON(input)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// withRecordings runs check in a schema of the test that has the table of the clips.
func withRecordings(t *testing.T, check func(context.Context, *database.Tx) error) {
	t.Helper()
	db := pgtest.Open(t)
	namespace := pgtest.Namespace(t, db)
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		for _, sql := range []string{
			`SET LOCAL search_path TO "` + namespace + `"`,
			`CREATE TABLE json_change_recordings (id bigint PRIMARY KEY, clip jsonb NOT NULL)`,
		} {
			if _, err := tx.Exec(t.Context(), sql); err != nil {
				return err
			}
		}
		return check(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestPostgresAddedProperty runs the release before the change and the ones after
// it against the same row.
func TestPostgresAddedProperty(t *testing.T) {
	before, after := Recordings, ChangedRecordings
	withRecordings(t, func(ctx context.Context, tx *database.Tx) error {
		readBefore := func() (Clip, error) {
			row, err := orm.RequireKey(ctx, tx, before.Table, 1)
			if err != nil {
				return Clip{}, err
			}
			return row.Clip.Decode()
		}
		readAfter := func() ClipWithIdentity {
			t.Helper()
			row, err := orm.RequireKey(ctx, tx, after.Table, 1)
			if err != nil {
				t.Fatal("the changed type cannot read the row", err)
			}
			clip, err := row.Clip.Decode()
			if err != nil {
				t.Fatal(err)
			}
			return clip
		}
		write := func(clip ClipWithIdentity) {
			t.Helper()
			if _, err := orm.Update(ctx, tx, after.Query(), after.Key(), 1, orm.Set(after.Clip, document(t, clip))); err != nil {
				t.Fatal(err)
			}
		}

		if _, err := orm.Insert(ctx, tx, before.Table, orm.Set(before.Key(), 1), orm.Set(before.Clip, document(t, Clip{Version: "v1", Frames: 10}))); err != nil {
			return err
		}
		if clip := readAfter(); clip.Version != "v1" || clip.Identity.IsSet() {
			t.Fatal("a row without the property", clip)
		}
		// The first release declares the property and leaves it unset, so a rollback reads its rows.
		write(ClipWithIdentity{Version: "v2", Frames: 20})
		if clip, err := readBefore(); err != nil || clip.Version != "v2" {
			t.Fatal("the release before cannot read a row without the new property", clip, err)
		}
		// The next release sets it. From here the release before the change cannot read the row.
		write(ClipWithIdentity{Version: "v3", Frames: 30, Identity: value.Set("a")})
		if identity, ok := readAfter().Identity.Get(); !ok || identity != "a" {
			t.Fatal("the new property is lost", identity, ok)
		}
		if _, err := readBefore(); !errors.Is(err, fault.Invalid) {
			t.Fatal("the release before accepted an unknown property; the guide says that it refuses it", err)
		}
		return nil
	})
}

// release is the code of one release: how it reads the number of a stored
// document, and how it stores the document again with another number.
type release struct {
	migration []string
	read      func(document string) (int, error)
	write     func(document string, number int) (string, error)
}

func releaseOf[T any](get func(T) int, set func(*T, int), migration ...string) release {
	decode := func(text string) (T, error) {
		stored, err := value.ParseJSON[T](text)
		if err != nil {
			var none T
			return none, err
		}
		return stored.Decode()
	}
	return release{
		migration: migration,
		read: func(text string) (int, error) {
			clip, err := decode(text)
			return get(clip), err
		},
		write: func(text string, number int) (string, error) {
			clip, err := decode(text)
			if err != nil {
				return "", err
			}
			set(&clip, number)
			stored, err := value.NewJSON(clip)
			if err != nil {
				return "", err
			}
			return stored.Text()
		},
	}
}

type clipWithoutFrames struct {
	Version string `json:"version"`
}

type clipWithOptionalFrames struct {
	Version string              `json:"version"`
	Frames  value.Optional[int] `json:"frames,omitzero"`
}

type clipWithNewName struct {
	Clip
	Count value.Optional[int] `json:"count,omitzero"`
}

type clipWithBothNames struct {
	clipWithOptionalFrames
	Count value.Optional[int] `json:"count,omitzero"`
}

type clipWithCount struct {
	Version string `json:"version"`
	Count   int    `json:"count"`
}

// deploy brings one release after the other to the same rows. While a release is
// deployed, and after a rollback, the one before it works on them too, so each must
// read what the other stored. It fails when one cannot, or reads an old number.
func deploy(ctx context.Context, tx *database.Tx, numbered bool, releases []release) error {
	const untouched, changed = 1, 2
	numbers := map[int]int{untouched: 10, changed: 10}
	for id := range numbers {
		if _, err := tx.Exec(ctx, `INSERT INTO json_change_recordings VALUES ($1, '{"version":"v1","frames":10}')`, id); err != nil {
			return err
		}
	}
	// work lets one release read every row and change one of them.
	work := func(number int) error {
		documents := make(map[int]string)
		for id, want := range numbers {
			var text string
			if err := database.ScanOne(ctx, tx, `SELECT clip::text FROM json_change_recordings WHERE id = $1`, []any{id}, &text); err != nil {
				return err
			}
			got, err := releases[number].read(text)
			if err != nil {
				return fmt.Errorf("release %d reads %s: %w", number, text, err)
			}
			if numbered && got != want {
				return fmt.Errorf("release %d reads %d from %s, not %d", number, got, text, want)
			}
			documents[id] = text
		}
		numbers[changed]++
		next, err := releases[number].write(documents[changed], numbers[changed])
		if err != nil {
			return fmt.Errorf("release %d stores %s again: %w", number, documents[changed], err)
		}
		_, err = tx.Exec(ctx, `UPDATE json_change_recordings SET clip = $1 WHERE id = $2`, next, changed)
		return err
	}
	for number := 1; number < len(releases); number++ {
		for _, sql := range releases[number].migration {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		// The release before serves after the migration, the new one follows, then a rollback and the new one again.
		for _, running := range []int{number - 1, number, number - 1, number} {
			if err := work(running); err != nil {
				return err
			}
		}
	}
	return nil
}

// TestPostgresRemovedAndRenamedProperty deploys the releases that the guide lists, and
// the shorter ways that it warns about.
func TestPostgresRemovedAndRenamedProperty(t *testing.T) {
	ordinary := releaseOf(func(c Clip) int { return c.Frames }, func(c *Clip, n int) { c.Frames = n })
	noNumber := func(clipWithOptionalFrames) int { return 0 }
	stillWritten := releaseOf(noNumber, func(c *clipWithOptionalFrames, n int) { c.Frames = value.Set(n) })
	notWritten := releaseOf(noNumber, func(c *clipWithOptionalFrames, _ int) { c.Frames = value.Optional[int]{} })
	removed := releaseOf(func(clipWithoutFrames) int { return 0 }, func(*clipWithoutFrames, int) {}, RemoveClipFrames().SQL...)

	oldNumber := func(c clipWithNewName) int { return c.Frames }
	onlyOldName := func(c *clipWithNewName, n int) { c.Frames, c.Count = n, value.Optional[int]{} }
	declared := releaseOf(oldNumber, onlyOldName)
	bothNames := releaseOf(newestNumber, func(c *clipWithBothNames, n int) { c.Frames, c.Count = value.Set(n), value.Set(n) })
	const copyNumber = `UPDATE json_change_recordings SET clip = jsonb_set(clip, '{count}', clip -> 'frames') WHERE NOT clip ? 'count'`
	onlyNewName := releaseOf(func(c clipWithBothNames) int { n, _ := c.Count.Get(); return n }, func(c *clipWithBothNames, n int) {
		c.Frames, c.Count = value.Optional[int]{}, value.Set(n)
	}, copyNumber)
	renamed := releaseOf(func(c clipWithCount) int { return c.Count }, func(c *clipWithCount, n int) { c.Count = n }, RemoveClipFrames().SQL...)

	for _, change := range []struct {
		name     string
		numbered bool
		fails    bool
		releases []release
	}{
		{"remove", false, false, []release{ordinary, stillWritten, notWritten, removed}},
		{"remove an ordinary field without the first step", false, true, []release{ordinary, notWritten, removed}},
		{"rename", true, false, []release{ordinary, declared, bothNames, onlyNewName, renamed}},
		{"copy the value in the release that adds the name", true, true, []release{ordinary, releaseOf(oldNumber, onlyOldName, copyNumber)}},
		{"keep the new name of a row after a rollback", true, true, []release{ordinary, releaseOf(oldNumber, func(c *clipWithNewName, n int) { c.Frames = n }), bothNames}},
	} {
		t.Run(change.name, func(t *testing.T) {
			withRecordings(t, func(ctx context.Context, tx *database.Tx) error {
				if err := deploy(ctx, tx, change.numbered, change.releases); (err != nil) != change.fails {
					t.Error("fails:", change.fails, "result:", err)
				} else if err != nil {
					t.Log(err)
				}
				return nil
			})
		})
	}
}

// newestNumber reads the new name, and the old one where the new one is missing.
func newestNumber(c clipWithBothNames) int {
	if n, ok := c.Count.Get(); ok {
		return n
	}
	n, _ := c.Frames.Get()
	return n
}

// The ways that look simpler fail on a stored row, as the guide says.
func TestRefusedDocumentChanges(t *testing.T) {
	type plain struct {
		Clip
		Identity string `json:"identity"`
	}
	type list struct {
		Clip
		Keyframes []int `json:"keyframes"`
	}
	type pointer struct {
		Clip
		Identity *string `json:"identity"`
	}
	type nullable struct {
		Clip
		Identity value.Nullable[string] `json:"identity"`
	}
	type untagged struct {
		Clip
		Identity value.Optional[string] `json:"identity"`
	}
	type state struct {
		Status models.Status `json:"status"`
	}
	const stored = `{"version":"v1","frames":10}`
	for name, err := range map[string]error{
		"an ordinary field reads a row without it":                  refusal[plain](stored),
		"a list reads a row without it":                             refusal[list](stored),
		"a pointer reads a row without it":                          refusal[pointer](stored),
		"a Nullable reads a row without it":                         refusal[nullable](stored),
		"the release before reads a row without its ordinary field": refusal[Clip](`{"version":"v2"}`),
		"an enum reads a case that it does not declare":             refusal[state](`{"status":"archived"}`),
	} {
		if !errors.Is(err, fault.Invalid) {
			t.Error(name, err)
		}
	}
	if err := refusal[untagged](stored); err != nil {
		t.Error("an Optional without omitzero refuses a row without it", err)
	}
	if _, err := value.NewJSON(untagged{}); !errors.Is(err, fault.Invalid) {
		t.Error("an unset Optional without omitzero was stored", err)
	}
}

func refusal[T any](document string) error {
	_, err := value.ParseJSON[T](document)
	return err
}
