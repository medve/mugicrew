import assert from 'node:assert/strict';
import test from 'node:test';
import {queueRowId} from './hitl-capacity.mjs';

test('reads the displayed ID when the title mentions a previous effort', () => {
  assert.equal(queueRowId('❯ ○· SIGNAL P2 · Reword after amw-dcy.2 landed · amw-dcy.3'), 'amw-dcy.3');
  assert.equal(queueRowId('○· INITIATIVE P2 · Sprint work · amw-k5h · all members closed'), 'amw-k5h');
  assert.equal(queueRowId('○· SIGNAL P2 · Reword after amw-dcy.2 land…'), undefined);
});
