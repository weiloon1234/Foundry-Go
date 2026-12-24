package password_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

func TestTestParametersHashAndCheckInTestBinary(t *testing.T) {
	config := password.DefaultConfig()
	policy, err := password.New(config)
	if err != nil {
		t.Fatal(err)
	}
	config.Parameters = password.TestParameters()
	hasher, err := password.New(config)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := password.NewPlaintext(secret.New("correct input"))
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := password.NewPlaintext(secret.New("wrong input"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := hasher.Hash(t.Context(), plain)
	if err != nil {
		t.Fatal(err)
	}
	if match, err := hasher.Check(t.Context(), plain, stored); err != nil || !match {
		t.Fatal("test parameters did not verify their own hash", err)
	}
	if match, err := hasher.Check(t.Context(), wrong, stored); err != nil || match {
		t.Fatal("test parameters accepted another password", err)
	}
	if needed, err := hasher.NeedsRehash(stored); err != nil || needed {
		t.Fatal("hash of the configured cost needs a rehash", err)
	}
	if needed, err := policy.NeedsRehash(stored); err != nil || !needed {
		t.Fatal("an ordinary policy kept a hash of the test cost", err)
	}
}

func TestTestParametersKeepEveryOtherRefusal(t *testing.T) {
	for name, alter := range map[string]func(*password.Config){
		"more memory":       func(c *password.Config) { c.Parameters.MemoryKiB++ },
		"more passes":       func(c *password.Config) { c.Parameters.Iterations++ },
		"more lanes":        func(c *password.Config) { c.Parameters.Parallelism++; c.Parameters.MemoryKiB *= 2 },
		"no verify limit":   func(c *password.Config) { c.VerifyLimit = password.Parameters{} },
		"no capacity":       func(c *password.Config) { c.MaxConcurrent = 0 },
		"no timeout":        func(c *password.Config) { c.Timeout = 0 },
		"bcrypt cost of 3":  func(c *password.Config) { c.MaxBcryptCost = 3 },
		"bcrypt cost of 32": func(c *password.Config) { c.MaxBcryptCost = 32 },
	} {
		config := password.DefaultConfig()
		config.Parameters = password.TestParameters()
		alter(&config)
		if _, err := password.New(config); !errors.Is(err, fault.Invalid) {
			t.Fatalf("%s: accepted beside the test parameters: %v", name, err)
		}
	}
}

func TestOrdinaryProgramRefusesTestParameters(t *testing.T) {
	testkit.TrackExternalInputs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "run", "./testdata/ordinaryprogram")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("ordinary program: %v\n%s", err, diagnostics.Bytes())
	}
	if string(output) != "default accepted: true, test parameters refused: true\n" {
		t.Fatalf("ordinary program answered %q", output)
	}
}
