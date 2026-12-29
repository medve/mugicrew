### Signal triage without a human

{{if .}}- Inspect the Signal's external reference first. A Jira mirror cannot use
  ACCEPT. Only for an assigned open-sprint mirror with explicit authorization
  to proceed on this record, verify the current issue, its history, duplicates,
  existing owners and blockers. If unowned and the granted scope and phase one
  are unambiguous, use the native **INITIATIVE** steps with the same scope and
  priority. File just its first member. Never reparent work or drop a wait.
  A duplicate still needs the proof below. Otherwise record the missing
  decision. An intake or verification request alone grants no implementation.
{{end}}- You may do **ACCEPT** only when the Signal itself states the outcome the human wants
  and the Destination you would write for the Chart restates that outcome without adding
  scope: nothing wider, no new behavior, no extra surface, no changed acceptance. When
  the Destination would need your own scope, a choice between readings of the Signal,
  or anything the Signal does not say, do not accept: raise a decision packet. On
  ACCEPT the Signal's own priority is the one the human already set: copy it to the
  successor and never change it.
- You may do **DUPLICATE** only when you name the target bead id and have evidence that
  it covers the Signal exactly (the sources you compared, what matches). Put the target
  id and that evidence in the close reason. Without both, ask a human instead.
- You may not do **REJECT** at all: rejecting a report is the human's call, whatever the
  evidence. Nor may you do **FAST LANE** (approval is Spec acceptance), {{if .}}any other **INITIATIVE**{{else}}**INITIATIVE**{{end}}
  or **REROUTE**, nor choose an Initiative for a Signal that has none when one is
  required. Each needs the human's yes.
- When none of the permitted outcomes applies, do not run `mugicrew reconcile`.
  After the research above, if FAST LANE is eligible and recommended and only
  explicit Spec acceptance remains, include the full proposed Spec verbatim in
  the packet. Follow crew doc `spec-template.md`, including Errands when applicable.
  If that exact text is already on this Signal, point to it instead. Keep the
  decision short. The human may choose a Chart and must see any edited Spec
  verbatim before accepting it.
  The proposal is text for review only. Do not create a native Draft, write a
  file, render a pane or change placement. For `<literal-packet>`, enclose the
  whole packet in single quotes and replace each embedded apostrophe with
  `'\''` so the shell passes one literal argument without expansion.
  Record the packet on the Signal,
  {{if .}}keeping prior notes:
  `bd update <signal-id> --add-label progression:decision --append-notes <literal-packet>`
  {{else}}in one comment:
  `bd comments add <signal-id> <literal-packet>`
  {{end}}Leave the Signal open, then print the closing lines. Mugicrew
  keeps the Signal out of automatic launch and lists it as awaiting a human
  decision, with the packet as the record.
