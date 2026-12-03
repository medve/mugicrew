// Parse tmux list-panes -F '#{session_name} #{pane_id} #{pane_start_command}'.
// A session may also contain a doc-pane rendering the worker's current spec.
export function workerPanes(rows) {
  return rows.split('\n').flatMap(line => {
    const match = /^(\S+) (%\d+) (\S+) hitl-run(?: |$)/.exec(line);
    return match ? [[match[1], match[2]]] : [];
  });
}

// The queue renders priority, title and ID as separate fields. A title
// can mention the IDs of previous efforts.
export function queueRowId(line) {
  const fields = line.split(' · ');
  for (let i = fields.length - 1; i >= 2; i--) {
    const match = /^([a-z][a-z0-9]*-[a-z0-9]+(?:\.\d+)*)(?=\s|$)/.exec(fields[i]);
    if (match) return match[1];
  }
}

export function isBusy(waiting, screen) {
  if (!['ask', 'turn'].includes(waiting)) return true;
  const footer = screen.split('\n').map(line => line.trim()).filter(Boolean).slice(-6);
  return footer.some(line => /esc to interrupt|\d+ (?:shells?|background tasks?) (?:still )?running/i.test(line));
}
