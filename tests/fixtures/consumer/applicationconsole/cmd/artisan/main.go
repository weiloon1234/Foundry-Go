// Command artisan is the whole entry point of an application console.
package main

import (
	"os"

	"foundry.test/consumer/applicationconsole"

	"github.com/weiloon1234/Foundry-Go/console"
)

// doc-example:begin console-main
func main() {
	os.Exit(int(console.Main(applicationconsole.Application(), applicationconsole.Commands()...)))
}

// doc-example:end console-main
