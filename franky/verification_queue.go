package franky

import (
	"encoding/json"
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/contract"
)

func localVerification(ctx contract.Ctx) (bool, *contract.LocalTestReceipt) {
	if queue, ok := ctx.(contract.LocalVerification); ok {
		return queue.VerificationQueue()
	}
	return false, nil
}

func withLocalVerification(ctx contract.Ctx, prompt string) string {
	enabled, receipt := localVerification(ctx)
	if !enabled && receipt == nil {
		return prompt
	}
	var out strings.Builder
	out.WriteString(prompt)
	if enabled {
		out.WriteString(`

## Native local verification queue

Run affected focused checks while editing. On a failure, reproduce the failing case first.
Submit the required full suite for the clean committed effort HEAD through the queue, using the repository's usual Make, Nx or test helper command. Submit other long local checks the same way. Use the normal argv array, including test filters and runner concurrency options. The dispatcher runs from the effort repository. For Project test-run.sh, pass the worktree argument and chosen files as usual. Submit one command per turn. Finish the turn with this JSON object and nothing after it:

    {"build_result":"queue-test","head":"<full git rev-parse HEAD>","command":["make","test-api"],"attempt":1}

The dispatcher keeps the checkout and returns after the actual test exits. End the turn after submitting the request. Keep attempt at 1 for each new command or revision. Increment it only to deliberately repeat a completed test on the same revision with the same command, such as after repairing a local test environment. Queue time uses none of the verification retry budget. Required tests and the exact-HEAD verification contract still apply.
`)
	}
	if receipt != nil {
		command, _ := json.Marshal(receipt.Argv)
		fmt.Fprintf(&out, "\nThe original stage is continuing after local test %s.\nCommand: %s\nRevision: %s\nAttempt: %d\nExit: %d\nLog: %s\n", receipt.ID, command, receipt.Head, receipt.Attempt, receipt.Exit, receipt.Log)
		if receipt.Error != "" {
			fmt.Fprintf(&out, "Runner error: %s\n", receipt.Error)
		}
		out.WriteString("Read the saved checkout and this log first. Reuse the result only when HEAD matches. Continue the next unfinished check, or report the observed failure and its reproduction. If this finished the required suite, include the command, result and log in your normal verification evidence. A resolved Conflict should continue from the saved rewrite before integrating.\n")
	}
	return out.String()
}
