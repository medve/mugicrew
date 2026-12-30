### Signal triage without a human

{{if .}}- Inspect the Signal's external reference first. Only a Signal whose `external_ref`
  starts with `jira-` is a Jira mirror. One that just names a Jira key is not: the
  mirror limits below do not apply to it. As a member of an open Initiative it can
  take ACCEPT under Placement. A phase the Initiative body already lists needs no new
  yes from a human once the phases before it are done, unless a human parked it or a
  recorded limit holds it. Then make its line live and ACCEPT, where `mugicrew triage
  member` says to park a later phase. Never FAST LANE it on this ground. Copy the
  Initiative's recorded authority limits, such as "plan only", into the Chart Notes.
- A Jira mirror cannot use ACCEPT. Only for an assigned open-sprint mirror with
  explicit authorization to proceed on this record, verify the current issue, its
  history, duplicates, existing owners and blockers. If unowned and the granted
  scope and phase one are unambiguous, use the native **INITIATIVE** steps with
  the same scope and priority. File just its first member. Never reparent work or drop a wait.
  A duplicate still needs the proof below. Otherwise record the missing
  decision. An intake or verification request alone grants no implementation.
{{end}}{{if .}}- A Jira mirror cannot use FAST LANE, REROUTE or adoption either.
- Decide routing yourself. Where to place a Signal, whether it takes a Chart or the
  FAST LANE, and whether anything is left to do are routine: the workspace has
  authorized them. Take the outcome you would recommend and record it with
  `bd comments add <signal-id>`: what you chose, the evidence, and what would
  change it. Never ask a human to confirm a recommendation you can support. This
  section replaces "ask the human" and "wait for the human's yes", above and in
  the output of `mugicrew triage member`, for the outcomes below, within their limits.
  - **Sources.** A Signal that a session filed is evidence of a problem. An `Order:`
    or `Initiative:` line or a `discovered-from` edge marks one. If you cannot tell who
    wrote a Signal, treat it as filed by a session. It is not
    a source for new behavior, scope or acceptance criteria: cite the requirement,
    recorded human decision or agreed behavior it restores. When sources allow two
    readings that lead to different behavior, a human chooses.
  - **ACCEPT** when such a source, or a Signal a human wrote, states the outcome. The
    Destination adds no product behavior beyond that source. Copy the Signal's
    priority to the successor and never change it.
  - **FAST LANE** when the Signal is sharp and all of this clearly holds: no open
    product or technical decision, one repository, at most about 500 changed
    lines without tests, and no infrastructure, access, new service or large
    data migration. Your recorded check of each condition stands in for Spec
    acceptance. An Errand-only Spec qualifies only when its steps are read-only
    checks or reviews. Write the body file, but open no pane. If a condition is
    uncertain, ACCEPT it instead.
  - **Placement.** Join the phase the work serves. Open a live phase, or adopt the
    Signal into an open Initiative, when a clause of that Initiative's Done when
    needs the work: quote the clause in your record. Take the context from where the
    code is. Merge into a same-context sibling only when its Destination already
    covers the work. Otherwise give the work its own live phase, or park it when it
    waits for an earlier one. Read the Initiative body again right before you
    rewrite it, and afterwards check that every other line is still there. Never
    change Done when, and never undo or advance a phase a human parked.
  - **DUPLICATE** only when you name the target bead id and have evidence that it
    covers the Signal exactly. Put the target id and that evidence in the close reason.
  - **REJECT** only when nothing is left to do: you checked that mainline already
    has the work, that a recorded decision dropped or replaced it, or that a
    verification Signal found all product work delivered, recorded an independent
    review, routed every defect and left only checks that need a sign-in to QA or,
    for a ticket already in testing or done, the checks its hand-off owns. Close it with
    `bd close <signal-id> --reason "rejected: <what you checked, with the revision or link>"`.
    Name no other bead in that command.
    A defect you could not reproduce, any other missing check and work you judge not
    worth doing are not proof that nothing is left.
  - **REROUTE** when `mugicrew triage locate` prints `only <id>` and the change
    restores what that Checkpoint's Spec already requires. A changed requirement is a human's.
- A human still decides: product behavior, scope or acceptance criteria that no
  source settles; price, billing or access rules; spending; a production or
  staging change; a message to a person; infrastructure or a permission; dropping
  wanted work; waiving a check; any other **INITIATIVE**; and lifting a hold. A shared or
  recorded limit on this Signal wins over this section.
{{else}}- You may do **ACCEPT** only when the Signal itself states the outcome the human wants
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
  evidence. Nor may you do **FAST LANE** (approval is Spec acceptance), **INITIATIVE**
  or **REROUTE**, nor choose an Initiative for a Signal that has none when one is
  required. Each needs the human's yes.
{{end}}- When none of the permitted outcomes applies, do not run `mugicrew reconcile`.
  {{if .}}Start the packet with one line: `Owner: human` when it needs one of the
  human decisions above, a new Initiative or new access. Use `Owner: operator` only
  for a technical failure that needs no new permission, or for a change that meets
  every FAST LANE condition but fits no Initiative: the operator may deliver that one
  under its own standing permission. For a human, write one question a newcomer understands, the options and your
  recommendation. Leave out everything you settled yourself.
  {{else}}After the research above, if FAST LANE is eligible and recommended and only
  explicit Spec acceptance remains, include the full proposed Spec verbatim in
  the packet. Follow crew doc `spec-template.md`, including Errands when applicable.
  If that exact text is already on this Signal, point to it instead. Keep the
  decision short. The human may choose a Chart and must see any edited Spec
  verbatim before accepting it.
  The proposal is text for review only. Do not create a native Draft, write a
  file, render a pane or change placement.
  {{end}}For `<literal-packet>`, enclose the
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
