# Names you might guess

Many calls that you know from Laravel exist in Foundry under another name, or as a
function instead of a method. When a name does not compile, search this page for it
without regard to upper and lower case. The comment above each call holds the names
that people try first.

The examples leave out the error checks to keep one call below one name. Every
`err` needs its check in real code. `models` is the application's model package with
`User` and `Order`.

## Queries

A condition, an order and a loaded relation are values from `database/orm`; a query
has no method for each kind of condition. Framework imports from
`github.com/weiloon1234/Foundry-Go`: `database`, `database/orm`, `database/orm/expr`,
`database/orm/rows`, `model`. Inputs: `email string`, `statuses []models.Status`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/queries.go#guessed-conditions -->
```go
u, orders := models.Users, models.UserLinks.Orders
q := u.Query().
	// where("email", v), Users.Email.Eq(v)
	Where(orm.Eq(u.Email, email)).
	// whereIn
	Where(orm.In(u.Status, statuses...)).
	// whereBetween
	Where(orm.Between(u.Age, 18, 65)).
	// whereNull, on a nullable column only
	Where(orm.IsNull(u.Nickname)).
	// orWhere
	Where(orm.Or(orm.Eq(u.Level, models.LevelAdvanced), orm.Gte(u.Age, 40))).
	// whereHas
	Where(orm.Has(orders.Where(orm.Gte(models.Orders.TotalCents, 100)))).
	// whereDoesntHave
	Where(orm.Not(orm.Has(orders.Where(orm.Eq(models.Orders.TotalCents, 0))))).
	// with("orders")
	With(orders).
	// orderByDesc, latest, Users.Age.Desc()
	OrderBy(orm.Desc(u.Age)).
	// skip, take
	Offset(0).Limit(5)
```

A query does not run itself. Pass it with a context and a database or transaction to
a function. Inputs: `ctx context.Context`, `db database.Executor`, `tx *database.Tx`,
`q orm.Query[models.User]`, `id model.ID[models.User]`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/queries.go#guessed-reads -->
```go
u, o := models.Users, models.Orders
// get, all, q.Get(ctx, db)
users, err := orm.All(ctx, db, q)
// first, q.First(ctx, db); the result is a value.Optional: user, found := first.Get()
first, err := orm.First(ctx, db, q)
// firstOrFail
one, err := orm.Require(ctx, db, q)
// find, Users.Find; a value.Optional too
byID, err := orm.Find(ctx, db, u.Table, id)
// findOrFail
user, err := orm.RequireKey(ctx, db, u.Table, id)
// count
count, err := orm.Count(ctx, db, q)
// exists
exists, err := orm.Exists(ctx, db, q)
// paginate
page, err := orm.Paginate(ctx, db, q, orm.Page(1, 20))
// pluck
emails, err := rows.ReadScalar(rows.SelectScalar(rows.From(q), expr.AsSelected(expr.Row(expr.Value(u.Email))))).All(ctx, db)
// sum, and likewise expr.Min, expr.Max and expr.Avg
total, err := rows.ReadScalar(rows.SelectScalar(rows.From(o.Query()), expr.AsSelected(expr.Sum(o.TotalCents)))).RequireFirst(ctx, db)
// lockForUpdate
locked, err := orm.FirstLocked(ctx, tx, orm.Lock(q))
// lockForUpdate()->findOrFail
lockedUser, err := orm.RequireKeyLocked(ctx, tx, u.Table, id)
```

A model has no `save` method. A write names the columns that it sets and returns the
stored model. Inputs: `db database.Transactor`, `email string`. See
[typed model writes](model-writes.md).

<!-- compiled-source: tests/fixtures/consumer/guessednames/queries.go#guessed-writes -->
```go
u := models.Users
// create, orm.Create
user, err := orm.Insert(ctx, db, u.Table,
	orm.Set(u.Email, email), orm.Set(u.Age, 29), orm.Set(u.Status, models.StatusActive), orm.Set(u.Level, models.LevelBasic))
// save, update, orm.Save(ctx, db, &user)
user, err = orm.Update(ctx, db, u.Query(), u.Key(), user.ID, orm.Set(u.Age, 30))
// increment
user, err = orm.Update(ctx, db, u.Query(), u.Key(), user.ID, orm.Increment(u.Age, 1))
// delete, destroy
user, err = orm.Delete(ctx, db, u.Query(), u.Key(), user.ID)
```

`DB::transaction` and `orm.InTransaction` are `db.Transaction(ctx, func(tx *database.Tx) error { ... })`.
A relation is declared once with `orm.HasManyOf` and its siblings, not as a method of
the model: see [typed model relations](model-relations.md).

## Jobs, events and schedules

`background.WelcomeJob` is a job of the application, declared with `jobs.Define`, and
`background.Welcome` its payload. Framework imports: `events`, `jobs`, `schedule`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/services.go#guessed-work -->
```go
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
```

`schedule.EveryHour` is `schedule.Hourly`.

`placed` is a [binding](notifications.md) of the application, made with
`notifications.Bind`, `input` its payload and `notifying.Delivery` the delivery job.
Framework imports: `database`, `jobs`, `notifications`. Inputs: `tx *database.Tx`,
`manager *notifications.Manager`, `producer *jobs.Outbox`, `user models.User`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/services.go#guessed-notifications -->
```go
// $user->notify, Notification::send
report, err := placed.Send(ctx, manager, user.FoundryReference(), input)
// ShouldQueue, placed.Enqueue: in a transaction, with the delivery job of the application
pending, err := placed.Capture(ctx, user.FoundryReference(), input, notifications.ID[models.User]{})
queued, err := pending.Enqueue(ctx, tx, manager, notifying.Delivery, producer)
```

## Cache and storage

`names` is a `cache.Cache[string, string]`, `views` a `cache.Counter[string]` and
`disk` a `*storage.Disk`. Framework imports: `cache`, `storage`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/services.go#guessed-stores -->
```go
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
```

## Users, passwords and mail

Framework imports: `auth`, `auth/password`, `email`. `authenticating.ReadOrder` is a
policy of the application, declared with `auth.DefinePolicy`. Inputs:
`ctx context.Context`, `guard auth.Guard[models.User]`, `order models.Order`,
`plain password.Plaintext`, `mailer *email.Mailer`, `to email.Address`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/services.go#guessed-accounts -->
```go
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
```

## Validation rules

Framework imports: `validation`, `validation/database` as `databasevalidation`,
`validation/imaging` as `imagingvalidation`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/services.go#guessed-rules -->
```go
// max:255 and min:8 of a text; validation.Max and Min compare numbers
validation.MaxLength[string](255), validation.MinLength[string](8),
// in:draft,published
validation.OneOf("draft", "published"),
// unique:users,email and exists:users,email, from validation/database
databasevalidation.Unique(db, u.Query(), u.Email), databasevalidation.Exists(db, u.Query(), u.Email),
```

`sometimes` is `validation.Optional(rules...)` on a `value.Optional` field, `confirmed`
is `validation.Confirmed(password, confirmation)` with the two typed fields, and
`image` is `imagingvalidation.Kinds`. The [rule table](validation-expanded.md#rule-coverage)
lists the rest.

## Values, time and console output

Inputs: `nickname value.Optional[string]`, `dates temporal.Service`, `streams cli.Streams`.
Framework imports: `cli`, `temporal`, `value`.

<!-- compiled-source: tests/fixtures/consumer/guessednames/services.go#guessed-values -->
```go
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
```

`cli.Command{Name: ..., Handle: ...}` is one of the
[three command declarations](application-console.md#recipe-console-commands).

## Tests

Framework imports: `application`, `auth/token`, `database`, `database/orm`, `testkit`,
`testkit/dbassert`, `testkit/http` as `httptest`, `testkit/jobs` as `jobstest`. The
[guide to isolated tests](isolated-http-tests.md#recipe-side-effects) builds the
application that they need.

<!-- compiled-source: tests/fixtures/consumer/guessednames/fakes_test.go#guessed-fakes -->
```go
// actingAs, testkit.ActingAs; ActingAsSession for a session guard
client = httptest.ActingAsToken(t, client, tokens, proof, token.IssueOptions[models.User]{Name: "test"})
// Queue::fake, assertPushed, testkit.FakeQueue: without a worker the job stays queued
jobstest.AssertPushed(t, connection.Dispatcher(), background.WelcomeJob, connection.DefaultQueue(), func(job background.Welcome) bool {
	return job.UserID == user.ID
})
// assertDatabaseHas
dbassert.AssertExists(t, t.Context(), db, func(ctx context.Context, db database.Executor) (bool, error) {
	return orm.Exists(ctx, db, models.Users.Query().Where(orm.Eq(models.Users.Email, user.Email)))
})
// travel, travelTo: a testkit.Clock passed with application.WithClock
clock.Advance(24 * time.Hour)
```
