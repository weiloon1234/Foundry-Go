package guessednames

import (
	"context"
	"fmt"
	"time"

	"foundry.test/consumer/authenticating"
	"foundry.test/consumer/background"
	"foundry.test/consumer/models"
	"foundry.test/consumer/notifying"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/cache"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/events"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/notifications"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/validation"
	databasevalidation "github.com/weiloon1234/Foundry-Go/validation/database"
	"github.com/weiloon1234/Foundry-Go/value"
)

func work(ctx context.Context, connection *jobs.Connection, payload background.Welcome, now time.Time, declaration schedule.Declaration, topic events.Topic[background.Welcome], bus *events.Bus) (schedule.Declaration, error) {
	// doc-example:begin guessed-work
	job, err := background.WelcomeJob.On(connection)
	// WelcomeJob::dispatch, jobs.Dispatch, dispatcher.Dispatch
	receipt, err := job.Dispatch(ctx, payload, jobs.Options[background.Welcome]{})
	// delay, job.DispatchAfter
	receipt, err = job.Dispatch(ctx, payload, jobs.Options[background.Welcome]{At: now.Add(time.Minute)})
	// withoutOverlapping, on a schedule.Declaration
	options := declaration.Options()
	options.WithoutOverlap = true
	declaration, err = declaration.With(options)
	// event(...), bus.Dispatch, topic.Publish
	err = topic.Dispatch(ctx, bus, payload)
	// doc-example:end guessed-work
	_ = receipt
	return declaration, err
}

func notify(ctx context.Context, tx *database.Tx, manager *notifications.Manager, producer *jobs.Outbox, placed notifying.OrdersBinding, user models.User, input notifying.OrderPlaced) error {
	// doc-example:begin guessed-notifications
	// $user->notify, Notification::send
	report, err := placed.Send(ctx, manager, user.FoundryReference(), input)
	// ShouldQueue, placed.Enqueue: in a transaction, with the delivery job of the application
	pending, err := placed.Capture(ctx, user.FoundryReference(), input, notifications.ID[models.User]{})
	queued, err := pending.Enqueue(ctx, tx, manager, notifying.Delivery, producer)
	// doc-example:end guessed-notifications
	_, _ = report, queued
	return err
}

func stores(ctx context.Context, names cache.Cache[string, string], views cache.Counter[string], load func(context.Context) (string, error), disk *storage.Disk, data []byte) error {
	// doc-example:begin guessed-stores
	// Cache::remember
	name, err := names.Remember(ctx, "user-1", cache.For(time.Hour), load)
	// Cache::forever
	err = names.Put(ctx, "user-1", name, cache.Forever())
	// Cache::has, names.Has
	found, err := names.Exists(ctx, "user-1")
	// Cache::forget, names.Delete
	found, err = names.Forget(ctx, "user-1")
	// Cache::increment, names.Increment: a counter is declared with cache.DefineCounter
	count, err := views.Increment(ctx, "user-1", 1, cache.For(time.Hour))

	key, err := storage.ParseKey("reports/annual.pdf")
	// Storage::put, disk.Put with bytes, disk.Store
	stored, err := disk.PutBytes(ctx, key, data, storage.PutOptions{ContentType: "application/pdf"})
	// Storage::get, disk.Get: at most 5 MiB here; disk.Open streams a larger object
	content, info, err := disk.ReadBytes(ctx, key, 5<<20, storage.ReadOptions{})
	// Storage::temporaryUrl
	link, err := disk.TemporaryURL(ctx, key, storage.LinkOptions{ExpiresIn: time.Hour})
	// doc-example:end guessed-stores
	_, _, _, _, _, _ = found, count, stored, content, info, link
	return err
}

func accounts(ctx context.Context, guard auth.Guard[models.User], order models.Order, plain password.Plaintext, mailer *email.Mailer, to email.Address) error {
	// doc-example:begin guessed-accounts
	// Auth::user, auth.User; a guarded handler receives the user as an argument
	user, err := guard.Require(ctx)
	// Gate::allows, can, auth.Can
	allowed, err := authenticating.ReadOrder.Allows(ctx, guard, order)
	// Gate::authorize
	err = authenticating.ReadOrder.Authorize(ctx, guard, order)
	// one hasher for the whole application
	hasher, err := password.New(password.DefaultConfig())
	// Hash::make, password.Hash(plain)
	hash, err := hasher.Hash(ctx, plain)
	// Hash::check, password.Check(plain, hash)
	matches, err := hasher.Check(ctx, plain, hash)
	// Mail::to, email.Message{To: ..., Subject: ..., HTML: ...}
	message := mailer.Message("Welcome", to).HTML("<p>Hello</p>").Text("Hello")
	result, err := mailer.Send(ctx, message, email.SendOptions{})
	// doc-example:end guessed-accounts
	_, _, _, _ = user, allowed, matches, result
	return err
}

func rules(db database.Executor) []validation.Rule[string] {
	u := models.Users
	return []validation.Rule[string]{
		// doc-example:begin guessed-rules
		// max:255 and min:8 of a text; validation.Max and Min compare numbers
		validation.MaxLength[string](255), validation.MinLength[string](8),
		// in:draft,published
		validation.OneOf("draft", "published"),
		// unique:users,email and exists:users,email, from validation/database
		databasevalidation.Unique(db, u.Query(), u.Email), databasevalidation.Exists(db, u.Query(), u.Email),
		// doc-example:end guessed-rules
	}
}

func values(nickname value.Optional[string], dates temporal.Service, streams cli.Streams) (value.Optional[string], error) {
	// doc-example:begin guessed-values
	// value.Some
	nickname = value.Set("Ada")
	// nickname.IsPresent, nickname.OrElse: test the second result
	name, ok := nickname.Get()
	if !ok {
		name = "nobody"
	}
	// now, temporal.Now().AddDays(1)
	now, err := dates.Now()
	tomorrow, err := dates.AddDays(now, 1)
	// $this->info, streams.Info
	_, err = fmt.Fprintln(streams.Out, name, tomorrow)
	// doc-example:end guessed-values
	return nickname, err
}
