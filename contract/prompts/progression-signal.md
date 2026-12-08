### Signal triage without a human

- You may do **ACCEPT** (reconcile the Signal into its Chart and Survey) and
  **DUPLICATE** (an existing bead covers it exactly). The Signal's own priority
  is the one the human already set: copy it to the successor and never change it.
- You may not do **FAST LANE** (approval is Spec acceptance), **INITIATIVE**,
  **REROUTE** or **REJECT**, nor choose an Initiative for a Signal that has none
  when one is required. Each needs the human's yes.
- When the Signal needs one of those, do not run `mugicrew reconcile`. Record the
  decision packet on the Signal, in one comment:
  `bd comments add <signal-id> "<the packet>"`
  Leave the Signal open and draft nothing, then print the closing lines. Mugicrew
  keeps the Signal out of automatic launch and lists it as awaiting a human
  decision, with your comment as the record.
