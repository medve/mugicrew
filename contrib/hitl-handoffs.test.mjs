import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import test from 'node:test';
import { captureWorkerPane, currentDraft, matchesMenu, pendingHandoff, receiptQuery } from './hitl-handoffs.mjs';

test('matches the selected question and the entire ordered confirmation', () => {
  const entry = { menuContext: 'Priority', menuChoice: 'Submit answers', reviewAnswers: ['Research', 'P2'] };
  const screen = 'Review your answers\nPriority\n→ Research\n→ P2\n❯ 1. Submit answers';
  assert.ok(matchesMenu(screen, entry));
  assert.equal(matchesMenu(screen + '\n→ Publish', entry), false);
  assert.equal(matchesMenu(screen.replace('P2', 'P3'), entry), false);
});

test('preserves unsubmitted user drafts and distinguishes menu submission from a text receipt', () => {
  assert.equal(currentDraft('❯ existing\n draft\n────\nstatus'), 'existing draft');
  assert.equal(currentDraft('running'), null);
  assert.ok(pendingHandoff({ inputAt: 'now' }));
  assert.equal(pendingHandoff({ inputAt: 'now', menuChoice: 'Continue' }), false);
});

test('recognizes delayed human input without counting tool attachments', () => {
  const attachment = { type: 'queued_command', humanTurn: true, commandMode: 'prompt', prompt: 'test message' };
  const rows = [{ type: 'attachment', attachment, timestamp: 'first' },
    { type: 'attachment', attachment: { ...attachment, humanTurn: false }, timestamp: 'second' }];
  assert.equal(execFileSync('jq', ['-rs', receiptQuery, '--arg', 'message', 'test message'],
    { input: rows.map(row => JSON.stringify(row)).join('\n'), encoding: 'utf8' }).trim(), 'first');
});

test('only ignores a disappeared target pane', () => {
  const fail = () => { throw Object.assign(new Error('tmux failed'), { stderr: "can't find pane: %11\n" }); };
  assert.equal(captureWorkerPane(fail, '%11'), '');
  assert.throws(() => captureWorkerPane(fail, '%1'));
});
