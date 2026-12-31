package main

// `amadeus diagnose` (H9.4): see package diagnose.

import (
	"context"
	"errors"
	"io"

	"amadeus/internal/diagnose"
)

func runDiagnose(ctx context.Context, args []string, out, errOut io.Writer) error {
	err := diagnose.Command(ctx, version, args, out, errOut)
	var usage diagnose.UsageError
	if errors.As(err, &usage) {
		return errSilent{usage.Unwrap()}
	}
	return err
}
