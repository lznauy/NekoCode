// Run with Node 24 and a local minimax-code checkout. Output metrics contain no model traffic.
import assert from 'node:assert/strict';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const checkout = process.argv[2];
if (!checkout) throw new Error('Pass the path to a minimax-code checkout');
const source = 'packages/agent-core/src/pi-turn-runner/llm-reply-loop-guard.ts';
const { LLMReplyLoopGuard } = await import(pathToFileURL(resolve(checkout, source)));
const text = (delta) => ({ type: 'text_delta', delta });
const think = (delta) => ({ type: 'thinking_delta', delta });
const lines = (n, fn) => Array.from({ length: n }, (_, i) => fn(i) + '\n').join('');
const reasoning = 'Check again.\n'.repeat(1024);
const tableRow = '| ready | pending |\n';
const fixtures = [
  ['thinking loop', 'loop', [think(reasoning)]],
  ['alternating text', 'loop', [text('Try again.\nStart over.\n'.repeat(512))]],
  ['unbroken word', 'loop', [text('again '.repeat(4096))]],
  ['Chinese sentences', 'loop', [think('重新计算。'.repeat(1024))]],
  ['numbered rows', 'valid', [text(lines(512, i => `| sample ${i} | ready |`))]],
  ['generated code', 'valid', [text(lines(512, i => `const value${i} = ${i};`))]],
  ['requested identical rows', 'valid', [text(tableRow.repeat(300) + '| end | done |\n')]],
  ['unrolled instructions', 'valid', [text('nop\n'.repeat(300) + 'ret\n')]],
  ['finite repeated check then answer', 'valid', [think('Check again.\n'.repeat(300)), text('The checksum matches.\n')]],
  ['two short channels', 'valid', [think('Check again.\n'.repeat(150)), text('Check again.\n'.repeat(150))]],
];

function measure(events, width, mode) {
  const guard = new LLMReplyLoopGuard();
  let received = 0;
  for (const { type, delta } of events) {
    for (let off = 0; off < delta.length; off += width) {
      const chunk = delta.slice(off, off + width);
      received += Buffer.byteLength(chunk);
      if (mode === 'off' || (mode === 'reasoning' && type !== 'thinking_delta')) continue;
      if (guard.feed({ type, delta: chunk })) return { stopped: true, received };
    }
  }
  return { stopped: false, received };
}

const report = [];
for (const [name, label, events] of fixtures) {
  for (const width of [1, 17, 128]) {
    const baseline = measure(events, width, 'off');
    const both = measure(events, width, 'both');
    const reasoningOnly = measure(events, width, 'reasoning');
    assert.equal(baseline.received, events.reduce((n, e) => n + Buffer.byteLength(e.delta), 0));
    report.push({ name, label, width, baseline, both, reasoningOnly });
  }
}
if (process.argv.includes('--fixtures')) {
  console.log(JSON.stringify(fixtures.map(([name, label, events]) => ({ name, label, events }))));
} else {
  console.log(JSON.stringify(report, null, 2));
}
