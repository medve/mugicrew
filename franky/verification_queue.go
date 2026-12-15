package franky

import (
	"encoding/json"
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/contract"
	"jayulabs.org/mugicrew/testqueue"
)

func localVerification(ctx contract.Ctx) (bool, *contract.LocalTestReceipt) {
	if queue, ok := ctx.(contract.LocalVerification); ok {
		return queue.VerificationQueue()
	}
	return false, nil
}

func withLocalVerification(ctx contract.Ctx, prompt string, managed bool) string {
	enabled, receipt := localVerification(ctx)
	var history []contract.LocalTestHistoryEntry
	if source, ok := ctx.(contract.LocalVerificationHistory); ok {
		history = source.VerificationHistory()
	}
	if !enabled && receipt == nil && len(history) == 0 {
		return prompt
	}
	var out strings.Builder
	out.WriteString(prompt)
	if enabled && !managed {
		out.WriteString(`

## Native local verification queue

Use the repository runner and its cleanup trap for local fixtures. For an extra disposable service, arrange cleanup on exit, including errors, before starting it. Stop only the exact containers created for this run. Preserve shared services and volumes.

Run short, affected checks directly as you edit. Use the repository defaults for parallel head and base runs. Keep independent checks separate so a short check can finish while a broad suite runs. Prefer direct argv over opaque shell bundles. Use the queue for shared database fixtures even with a narrow filter.

Submit long checks from Verification scope (including diagnostic reruns and browser stacks) for the clean committed effort HEAD. Use the repository command's argv array with its filters and runner options. The dispatcher runs from the effort repository. For test-run.sh, pass the worktree and chosen files as usual. Only under resource pressure, to opt into a serial base/head pair, start the array with ["env","TEST_RUN_BASE_SERIAL=1", ...]. Do not start these in a background shell or poll their logs. Submit one command per turn. Finish the turn with this JSON object and nothing after it:

    {"build_result":"queue-test","head":"<full git rev-parse HEAD>","command":["make","test-api"],"attempt":1}

The dispatcher keeps the checkout and returns after the actual test exits. End the turn after submitting the request. Keep attempt at 1 for each new command or revision. After a real repair, a repeat on the same revision requires the next attempt and "detail":"<previous receipt ID>: <what you fixed and how>". Queue time uses none of the verification retry budget. Required tests and the exact-HEAD verification contract still apply.
`)
	}
	if receipt != nil {
		command, _ := json.Marshal(receipt.Argv)
		if name := testqueue.StackName(receipt.Argv); name != "" {
			command, _ = json.Marshal([]string{name, receipt.Argv[5]})
		}
		fmt.Fprintf(&out, "\nThe original stage is continuing after local test %s.\nCommand: %s\nRevision: %s\nAttempt: %d\nExit: %d\nLog: %s\n", receipt.ID, command, receipt.Head, receipt.Attempt, receipt.Exit, receipt.Log)
		if enabled && len(receipt.FailedCommand) > 0 {
			out.WriteString("\nFor focused diagnosis after committing a code repair, use queue-test with \"check\":\"@failed\" and attempt 1 on the repaired HEAD. This runs only failing files with the same base. Keep required final coverage pending.\n")
		}
		if receipt.Summary != "" {
			fmt.Fprintln(&out, receipt.Summary)
		}
		if c := receipt.Results[contract.CommandKey(receipt.Argv)]; managed && c.Alternate && c.ID == receipt.ID {
			files, _ := json.Marshal(c.Unmapped)
			fmt.Fprintf(&out, "Separate proof required. @plan cannot cover these skips. Reuse valid same-head evidence or run missing scoped checks. Return one checks entry per exact name with actual evidence, or hold for missing proof. Only request @plan for other outstanding commands. Names: %s\n", files)
		}
		if receipt.Error != "" {
			fmt.Fprintf(&out, "Runner error: %s\n", receipt.Error)
		}
		out.WriteString("Check the saved HEAD and read this log first. Apply Verification scope to the outcome and continue with the next unfinished check or report the failure and its reproduction. Include the command, result and log in your verification evidence. A resolved Conflict should continue from the saved rewrite before integrating.\n")
	}
	if len(history) != 0 {
		out.WriteString("\n## Earlier local test receipts\n\nUse these receipts to locate earlier results and diagnose repeat failures. Each revision is the historical checkout. A matching signature or revision alone does not establish verification. Apply Verification scope and verify the exact command, scope, base, runtime and current revision before claiming a check passed.\n")
		for _, entry := range history {
			fmt.Fprintf(&out, "\n- Stage %q, request %s, signature %q, revision %s, attempt %d, exit %d, log %q", entry.Owner, entry.ID, entry.Signature, entry.Head, entry.Attempt, entry.Exit, entry.Log)
		}
	}
	return out.String()
}
