package storage_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/storage/local"
)

// ExampleDeclaration_Bind declares a disk once, binds it to the local adapter
// and publishes an object. A configured application takes its disks from
// application.Services.Storage, where Declaration.Resolve finds this one.
func ExampleDeclaration_Bind() {
	ctx := context.Background()
	uploads := storage.DefineDisk("uploads")

	backend, err := local.Open(ctx, local.DefaultConfig("/var/lib/shop/uploads"))
	if err != nil {
		log.Fatal(err)
	}
	disk, err := uploads.Bind(backend, storage.DefaultConfig())
	if err != nil {
		log.Fatal(err)
	}
	key, err := storage.ParseKey("invoices/2026/a-100.txt")
	if err != nil {
		log.Fatal(err)
	}
	stored, err := disk.PutBytes(ctx, key, []byte("paid"), storage.PutOptions{ContentType: "text/plain", Condition: storage.IfAbsent()})
	if err != nil {
		log.Fatal(err)
	}
	log.Print(stored)
}
