import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import { parse } from 'yaml';
import { checkingStage, timeLeft, type CheckingStep } from './checkingStage';

interface Case { name: string; step: CheckingStep; turns: number; elapsedMs: number; left?: string; stage: string; time?: string; note?: string }
interface TimeLeftCase { name: string; from: number; done: number; total: number; elapsedMs: number; text?: string }
const fixture = parse(readFileSync(resolve(process.cwd(), 'src/lib/share/testdata/checking-stages.yaml'), 'utf8')) as { requiredNames: string[]; cases: Case[]; requiredTimeLeft: string[]; timeLeft: TimeLeftCase[] };

describe('checkingStage', () => {
  it('holds exactly the required cases', () => {
    expect(fixture.cases.map((row) => row.name).sort()).toEqual([...fixture.requiredNames].sort());
  });
  for (const row of fixture.cases) {
    it(row.name, () => {
      const said = checkingStage(row.step, { turns: row.turns, elapsedMs: row.elapsedMs, left: row.left });
      expect(said).toEqual({ stage: row.stage, ...(row.time ? { time: row.time } : {}), ...(row.note ? { note: row.note } : {}) });
    });
  }
});

describe('timeLeft', () => {
  it('holds exactly the required cases', () => {
    expect(fixture.timeLeft.map((row) => row.name)).toEqual(fixture.requiredTimeLeft);
  });
  it.each(fixture.timeLeft)('$name', ({ name: _name, text, ...measured }) => {
    expect(timeLeft(measured)).toBe(text);
  });
});
