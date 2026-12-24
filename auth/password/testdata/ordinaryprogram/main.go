// Command ordinaryprogram prints how a program that go test did not build answers
// the password test parameters.
package main

import (
	"errors"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func main() {
	config := password.DefaultConfig()
	_, ordinary := password.New(config)
	config.Parameters = password.TestParameters()
	_, test := password.New(config)
	fmt.Printf("default accepted: %t, test parameters refused: %t\n", ordinary == nil, errors.Is(test, fault.Invalid))
}
