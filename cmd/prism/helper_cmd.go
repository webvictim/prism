package main

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

// helperCommand is a short question to a tool prism is about to launch
// (which login, which models), bounded by ctx. ctx kills only the process
// itself, and the os/exec package then waits for whatever else holds its
// output open: a tool behind a wrapper script held a launch up for as long
// as the wrapper's child ran, whatever the limit. WaitDelay ends that wait.
func helperCommand(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = time.Second
	return cmd
}

// helperResult is a helper's error, nil when it succeeded but left a child
// holding its output open: what it had to say is in by then.
func helperResult(err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}
