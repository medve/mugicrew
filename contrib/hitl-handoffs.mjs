import { existsSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

export function pendingHandoff(entry) {
  return !entry.sentAt && !(entry.menuChoice && entry.inputAt);
}

// A worker can exit between list-panes and capture-pane.
export function captureWorkerPane(tmux, pane) {
  try {
    return tmux('capture-pane', '-pt', pane);
  } catch (error) {
    if (String(error.stderr).trim() === "can't find pane: " + pane) return '';
    throw error;
  }
}

// A human prompt may be queued while the worker finishes its previous turn.
export const receiptQuery = `
  [.[] | . as $entry |
    (if .type == "user" then .message.content
     elif .type == "attachment" and .attachment.type == "queued_command"
          and .attachment.humanTurn == true and .attachment.commandMode == "prompt"
     then .attachment.prompt else empty end) |
    (if type == "array" then .[] | select(.type == "text") | .text else . end) |
    select(type == "string" and contains($message)) | $entry.timestamp]
  | last // empty`;

export function matchesMenu(view, entry) {
  const lines = view.split('\n').map(line => line.trim());
  if (!view.includes(entry.menuContext) || !lines.includes('❯ 1. ' + entry.menuChoice)) return false;
  if (!entry.reviewAnswers) return view.includes('Enter to select');
  const answers = lines.filter(line => line.startsWith('→ ')).map(line => line.slice(2));
  return view.includes('Review your answers') &&
    answers.length === entry.reviewAnswers.length &&
    answers.every((answer, index) => answer === entry.reviewAnswers[index]);
}

function normalized(text) {
  return text.trim().replace(/\s+/g, ' ');
}

export function currentDraft(view) {
  const lines = view.split('\n');
  const index = lines.findLastIndex(line => line.startsWith('❯'));
  if (index < 0) return null;
  return normalized(lines.slice(index).join('\n').split('─')[0].slice(1));
}

// Called under the dispatcher's admission lock. The caller owns capacity and
// quota checks. Only the supplied, idle native session can receive an answer.
export async function deliverHandoff(capacity, { file, panes, tmux, screen, receipt, gate }) {
  if (!capacity.available || !existsSync(file)) return false;
  const entries = JSON.parse(readFileSync(file, 'utf8'));
  const persist = () => {
    writeFileSync(file + '.tmp', JSON.stringify(entries, null, 2) + '\n', { mode: 0o600 });
    renameSync(file + '.tmp', file);
  };
  const sessions = new Map(panes().map(([name, pane]) => [name.replaceAll('_', '.'), pane]));
  for (const entry of entries) {
    if (entry.sentAt || !capacity.idle.includes(entry.id)) continue;
    const pane = sessions.get(entry.id);
    if (!pane) continue;
    const waiting = tmux('display-message', '-p', '-t', pane, '#{@waiting}');
    if (entry.menuChoice) {
      if (entry.inputAt || waiting !== 'ask' || !matchesMenu(screen(pane), entry)) continue;
      gate();
      entry.inputAt = new Date().toISOString();
      entry.pane = pane;
      persist();
      tmux('send-keys', '-t', pane, 'Enter');
      return true;
    }
    if (waiting !== 'turn') continue;
    const accepted = receipt(pane, entry.text);
    if (accepted) {
      entry.sentAt = accepted;
      persist();
      continue;
    }
    const view = screen(pane);
    if (entry.inputAt) {
      if (entry.retried || !view.split('\n').slice(-6).some(line => /^❯.*\[Pasted text #/.test(line))) continue;
      gate();
      entry.retried = true;
    } else {
      const draft = currentDraft(view);
      if (draft === null || (draft && draft !== normalized(entry.text) && draft !== entry.replaceDraft)) continue;
      gate();
      if (draft !== normalized(entry.text)) {
        if (draft) tmux('send-keys', '-t', pane, 'C-u');
        tmux('send-keys', '-t', pane, '-l', entry.text);
      }
    }
    await sleep(250);
    entry.inputAt = new Date().toISOString();
    entry.pane = pane;
    persist();
    tmux('send-keys', '-t', pane, 'Enter');
    await sleep(650);
    entry.sentAt = receipt(pane, entry.text) || undefined;
    persist();
    return true;
  }
  return false;
}
