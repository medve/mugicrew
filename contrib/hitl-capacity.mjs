// Parse tmux list-panes -F '#{session_name} #{pane_id} #{pane_start_command}'.
// A session may also contain a doc-pane rendering the worker's current spec.
export function workerPanes(rows) {
  return rows.split('\n').flatMap(line => {
    const match = /^(\S+) (%\d+) (\S+) hitl-run(?: |$)/.exec(line);
    return match ? [[match[1], match[2]]] : [];
  });
}

export function isBusy(waiting, screen) {
  if (!['ask', 'turn'].includes(waiting)) return true;
  const footer = screen.split('\n').map(line => line.trim()).filter(Boolean).slice(-6);
  return footer.some(line => /esc to interrupt|\d+ (?:shells?|background tasks?) (?:still )?running/i.test(line));
}
