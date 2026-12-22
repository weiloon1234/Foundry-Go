package email_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/email/memory"
)

// ExampleNew builds a mailer on the memory driver, which retains messages for
// inspection instead of sending them, and sends one. A configured application
// takes its mailer from application.Services.Mailer.
func ExampleNew() {
	ctx := context.Background()
	driver, err := memory.New(16)
	if err != nil {
		log.Fatal(err)
	}
	mailer, err := email.New(driver, nil, email.DefaultConfig(), nil)
	if err != nil {
		log.Fatal(err)
	}
	from, err := email.ParseAddress("shop@example.com")
	if err != nil {
		log.Fatal(err)
	}
	to, err := email.ParseAddress("ada@example.com")
	if err != nil {
		log.Fatal(err)
	}
	message := email.NewMessage(from, "Your receipt", to).Text("Thank you.")
	if _, err := mailer.Send(ctx, message, email.SendOptions{}); err != nil {
		log.Fatal(err)
	}
	log.Print(len(driver.Messages()))
}
