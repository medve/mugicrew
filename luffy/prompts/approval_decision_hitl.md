

## Resolve the recorded decision before publication

Read the question in the notes of %[1]s. Check the full diff at %[2]s and
the cited decisions. Present the unresolved choice to the human. Keep the
Approval open and the decision label intact if the pin differs or the human
does not authorize the choice and the packet. Use the existing rework option
if requested.

Only after the human confirms both, record their answer and its source in
Approval History and end that section with this exact line before writing
the packet:

    %[3]s

After writing it, run `bd label remove %[1]s progression:decision` before
the normal approve step. On GitLab this allows a Draft only. The human still
approves by un-drafting it.
