# ADR 0477: a land never overwrites a colleague's commits on the Forge branch

Amend ADRs 0189, 0210, 0213 and 0203 for the gitlab strategy's forced push.
Before it, git fetches the mainline tracking ref and the Forge branch tip
(objects only: `--refmap=`, so no tracking ref for the branch) and lists the
commits on the tip that the pin and the mainline lack and that are not
patch-equivalent to a commit on the pin. A commit is foreign when its author
or committer email differs (case-insensitively) from the repository's
`user.email`, so a colleague's amend of our commit counts. A merge counts only
when `git show --remerge-diff` is not empty (a conflict resolution or an extra
edit); a clean merge of mainline does not. Any foreign commit refuses the push
with `*git.ForeignCommits` (branch, tip, author names and subjects, never
emails). Our own commits, a missing branch and a failed read behave as before:
the first two push, the read error is returned unpushed. The push leases the
tip it read (`--force-with-lease`, an empty expect for a missing branch), so a
push that arrives in between is refused, not erased, and the next tick reads
again. The lineage MR's push gets the same guard and lease; its error surfaces
as is.

Jinbe turns the refusal into one hold, idempotent on `Foreign tip: <sha>`: a
Critique blocking a Checkpoint, a hold Errand for a Chart (as their failed
pipelines). It asks to bring each change into the branch (cherry-pick or by
hand), naming the colleague with a Co-authored-by line (integration squashes
under our identity, so authorship does not survive), to prefer the colleague's
version when our branch already meets its purpose, to say so in the close
reason when nothing is left, and never to drop a change silently. The Landing
closes obsolete. An Approval's MR open files the hold and still errors; while
the hold is open the loop's verdict holds an auto-approved Approval as
defect-open, so it burns no session. The tip moves and a fresh Review,
Approval and Landing follow.

If the pin has moved, luffy retires the Approval before any session (`ApprovalObsoletedReason`; paused, awaiting-undraft and unreadable heads are left alone), so a Chart does not stay undrained and a Checkpoint's Review follows; the MR-open refusal stays as a backstop. The foreign-tip Critique is filed even beside an unrelated open Critique.

A closed hold with that key marks the tip handled (`MRPresentation.Handled`),
so the push may proceed; a newer tip is a new key. Because the old Approval can
outlive the fix, an Approval's MR open also refuses unless the container
branch head is the Approval's pin. A revert MR has no container to hold: the
error surfaces.
