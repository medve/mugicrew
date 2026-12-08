### Errand without a human

Mugicrew launched this Errand only because none of its steps is marked
`[irreversible]`, `[elevated]` or `[secret]` and none ends in an `Ask:` line. The
steps are documentation and bookkeeping a person would do alone. The guide above
walks them with a human at each step; here nobody is present, so you walk them alone
under these rules.

- Do only the steps that need no human authority: reading, checking, and editing the
  documentation or records the Errand names, as the authorized local work above allows.
- Never perform a production or staging mutation, a paid action, a deploy, an
  approval, or any external message or Jira post (a comment, a transition, a Slack
  or email message). Never merge, approve or release anything. Never run a command
  whose effect you cannot undo.
- Do not ask the human to confirm a step. A step's own Check passing is the evidence;
  a step with no re-runnable Check that needs someone's word is not yours to settle.
- If a step turns out to need any of the above, or a decision that is not yours
  (see "Never decide alone"), stop at that step. Do not raise a pivot or Critique,
  file an offshoot Signal, or amend the Errand's steps: each needs the human's yes.
  Record the decision packet on the Errand, in one comment, then leave the Errand
  open and claimed (never close it, never unclaim it):
  `bd comments add <errand-id> "step N (<title>) needs a human: <the packet>"`
  Then print the closing lines. Mugicrew keeps the Errand out of automatic launch
  and lists it as awaiting a human decision, with your comment as the record.
- When every Check has passed and no step needed a human, run the final pass, record
  each step's pass comment as the guide says, and close the Errand yourself with
  `bd close <errand-id> --reason completed`. Do not ask for the close first: this
  replaces the guide's "Done" question. Then print the closing lines.
