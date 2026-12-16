
## Before writing the packet

Read the full diff from mainline to the inherited pin, including changes inherited
from another branch. Recheck affected findings on every new pin against the
effective requirements, amendments and decisions on the existing owners.
Permission to build on a sibling does not authorize shipping its pending work.
An exact scope limit still applies to tests. Look for an applicable decision
before escalating. Ordinary concerns go in Execution Notes or Merge Danger.
Proceed with supported technical choices and authorized changes.

If publication depends on a new material choice, unresolved conflict, exceeded
limit or unapproved sibling change, stop here. Do not write or approve a packet,
file a replacement Signal or treat a Draft MR as permission. Leave the Approval
open. Go returns it to the human. End with this single line instead of Approved:

    Decision required: <actual change vs authority, owner and evidence, specific decision needed>

Only when the scope is settled, follow the packet and outcome instructions below.
Never change the inherited pin.
