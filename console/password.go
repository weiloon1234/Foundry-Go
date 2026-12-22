package console

import (
	"context"
	"io"
	"strings"

	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// ReadPassword reads one bounded password line from a command's input, so a
// password is never a command argument. One trailing line ending is removed.
// Cancelling ctx returns its error even while a read of in is still blocked;
// that read keeps using in until it returns.
//
// Example: plain, err := console.ReadPassword(ctx, streams.In)
func ReadPassword(ctx context.Context, in io.Reader) (password.Plaintext, error) {
	if ctx == nil || in == nil {
		return password.Plaintext{}, safeerror.NewFault(fault.Invalid, "reading a password requires a context and input")
	}
	if err := ctx.Err(); err != nil {
		return password.Plaintext{}, err
	}
	// why: closing a blocking descriptor does not end a read that already waits
	// in it, so the read runs apart and cancellation stops waiting for it.
	var raw []byte
	done := make(chan error, 1)
	go func() {
		done <- callback.Isolated("read password input", func() (err error) {
			raw, err = io.ReadAll(io.LimitReader(in, password.MaxPasswordBytes+3))
			return err
		})
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	// why: raw belongs to the reader until done delivers, which this return
	// does not wait for.
	if ctx.Err() != nil {
		return password.Plaintext{}, ctx.Err()
	}
	if err != nil {
		return password.Plaintext{}, safeerror.NewFault(fault.Invalid, "cannot read password from stdin")
	}
	input := string(raw)
	if strings.HasSuffix(input, "\r\n") {
		input = strings.TrimSuffix(input, "\r\n")
	} else {
		input = strings.TrimSuffix(input, "\n")
	}
	if len(input) > password.MaxPasswordBytes || strings.ContainsAny(input, "\r\n") {
		return password.Plaintext{}, safeerror.NewFault(fault.Invalid, "stdin must contain one bounded password")
	}
	return password.NewPlaintext(secret.New(input))
}
