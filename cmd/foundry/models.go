package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"github.com/weiloon1234/Foundry-Go/internal/modelcheck"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

func runModels(ctx context.Context, args []string, stdout, stderr io.Writer) (resultErr error) {
	const usage = "usage: foundry models check [--dir .] [--timeout 5m] [./...]\nCheck that table-backed models are declared only through the generator, that the CHECK value list of an enum column in the migrations equals its enum, that every migration function is registered, that no statement drops the changed copy a query builder returns, and that no model insert omits a required field. No files are changed.\n--timeout bounds how long the CLI waits, including parsing and type checking; expiry exits with status 124."
	if handled, err := subcommandHelp(args, stdout, usage); handled {
		return err
	}
	if len(args) == 0 || args[0] != "check" {
		return clidiag.Usage(usage)
	}
	flags := flag.NewFlagSet("models check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", ".", "consumer module or package directory")
	timeout := flags.Duration("timeout", 5*time.Minute, "maximum CLI wait for loading and analysis; expiry exits with status 124")
	if err := cli.ParseFlags(flags, args[1:]); err != nil {
		return err
	}
	if *timeout <= 0 {
		return clidiag.Usage("models check timeout must be positive")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	defer func() {
		if ctx.Err() != nil {
			resultErr = ctx.Err()
		}
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	report, err := modelcheck.Check(ctx, *dir, flags.Args())
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if err := printFindings(stdout, *dir, report.Findings); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(report.Findings) > 0 {
		return safeerror.New(fmt.Sprintf("models check: %d finding(s); each names the guide that teaches its fix", len(report.Findings)))
	}
	_, err = fmt.Fprintf(stdout, "Model tables are declared through the generator, %s %s every migration is registered and no query builder result is dropped.\n", enumSummary(report), insertSummary(report))
	return err
}

// enumSummary says what the enum list check compared, so a clean result is not read
// as a claim about columns it did not examine.
func enumSummary(report modelcheck.Report) string {
	if report.EnumColumns == 0 {
		return "there is no enum column to compare,"
	}
	return fmt.Sprintf("%d of %d enum columns were compared with their CHECK constraints and none rejects a case (the rest have none; foreign keys, triggers and tests across columns are not read),", report.EnumCompared, report.EnumColumns)
}

// insertSummary says how many inserts were compared, for the same reason as enumSummary.
func insertSummary(report modelcheck.Report) string {
	if report.Inserts == 0 {
		return "there is no model insert to compare,"
	}
	return fmt.Sprintf("%d of %d model inserts were compared with the required fields and none omits one (the rest build their list out of sight or use a model with hooks, observers or a handwritten table; FirstOrCreate and the other lookup writes are not read),", report.InsertsCompared, report.Inserts)
}
