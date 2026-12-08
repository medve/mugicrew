### Signal triage without a human

- You may do **ACCEPT** only when the Signal itself states the outcome the human wants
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
- When the Signal needs one of those, or you cannot meet the ACCEPT or DUPLICATE
  condition, do not run `mugicrew reconcile`. Record the decision packet on the Signal,
  in one comment:
  `bd comments add <signal-id> "<the packet>"`
  Leave the Signal open and draft nothing, then print the closing lines. Mugicrew
  keeps the Signal out of automatic launch and lists it as awaiting a human
  decision, with your comment as the record.
