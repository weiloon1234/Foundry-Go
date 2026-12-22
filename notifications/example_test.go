package notifications_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/notifications"
)

// Member stands for the application's authenticated model.
type Member struct{ Name string }

// FoundryIdentity supplies the stored identity; generated models declare it.
func (Member) FoundryIdentity() (model.Identity, error) {
	return model.ParseIdentity("members", `1`)
}

// ExampleBind declares a notification, its recipient and a database inbox
// channel, then sends it. Register binding.Registration() in
// application.FeatureDeclarations.Notifications.
func ExampleBind() {
	ctx := context.Background()
	var (
		provider  auth.Provider[Member, int64] // the application's auth declarations
		guard     auth.Guard[Member]
		reference model.Reference[Member, int64] // the recipient being notified
		manager   *notifications.Manager         // application.Services.Notifications
	)
	shipped := notifications.Define("orders.shipped", 1, contract.StringJSON[string]())
	recipient := notifications.DefineRecipient("members", provider, guard,
		func(context.Context, Member, notifications.Name, notifications.ChannelID) (bool, error) {
			return true, nil
		})
	inbox := notifications.Database("inbox", contract.StringJSON[string](),
		func(_ context.Context, member Member, _ notifications.DeliveryContext, order string) (string, error) {
			return member.Name + ", order " + order + " has shipped", nil
		})
	binding := notifications.Bind(shipped, recipient, inbox.Channel())

	report, err := binding.Send(ctx, manager, reference, "A-100")
	if err != nil {
		log.Fatal(err)
	}
	log.Print(report.ID)
}
