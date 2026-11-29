import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, existsSync, rmSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';
import { parse } from 'yaml';
import { acquireLifecycle, bounded, ownedGroups, start } from './lib/owned-lifecycle.mjs';
import { seedConfiguredConfigHome, seedConfiguredSandbox } from './lib/configured-sandbox.mjs';

const LIFECYCLE_CHILD = fileURLToPath(new URL('./lib/lifecycle-child.mjs', import.meta.url));
const Mode = Object.freeze({ Environment: 'environment' });
const f = parse(readFileSync(new URL('./testdata/lifecycle.yaml', import.meta.url), 'utf8'));
assert.deepEqual(new Set(f.cases.map(c => c.name)), new Set(f.requiredNames));
for (const row of f.cases) test(row.name, { timeout: 20000 }, async t => {
  const root = mkdtempSync(join(tmpdir(), 'peasant-journey-test-'));
  const cleanups = [() => rmSync(root, { recursive: true, force: true })];
  t.after(async () => { for (const cleanup of cleanups.reverse()) await cleanup(); });
  if (row.mode === 'config-relative') { assert.throws(() => seedConfiguredSandbox({ XDG_CONFIG_HOME: 'config' }), new RegExp(row.error)); assert.throws(() => seedConfiguredSandbox({}), new RegExp(row.error)); return; }
  if (row.mode === 'config-home') {
    const home = join(root, 'config-dir'), expected = join(home, row.relativePath);
    assert.equal(seedConfiguredConfigHome(home), expected);
    assert.equal(readFileSync(expected, 'utf8'), row.content);
    assert.equal(statSync(expected).mode & 0o777, row.fileMode);
    assert.throws(() => seedConfiguredConfigHome('config-dir'), /not an absolute path/);
    return;
  }
  if (row.mode === 'config-seed' || row.mode === 'config-reseed') {
    const env = { XDG_CONFIG_HOME: join(root, 'config') }, expected = join(env.XDG_CONFIG_HOME, row.relativePath);
    assert.equal(existsSync(expected), false);
    assert.equal(seedConfiguredSandbox(env), expected);
    if (row.mode === 'config-reseed') { rmSync(env.XDG_CONFIG_HOME, { recursive: true, force: true }); assert.equal(existsSync(expected), false); assert.equal(seedConfiguredSandbox(env), expected); }
    assert.equal(readFileSync(expected, 'utf8'), row.content);
    assert.deepEqual(parse(readFileSync(expected, 'utf8')), parse(row.content));
    if (row.fileMode !== undefined) assert.equal(statSync(expected).mode & 0o777, row.fileMode);
    return;
  }
  const directory = join(root, 'owner');
  const acquire = () => acquireLifecycle(directory, row);
  function peer(mode = 'hold', extraEnv = {}) {
    const child = start(process.execPath, [new URL('./lib/lifecycle-peer.mjs', import.meta.url).pathname, directory, mode], { stdio: ['pipe', 'pipe', 'inherit'], env: { ...process.env, ...extraEnv } });
    const ready = new Promise(done => child.child.stdout.once('data', data => done(JSON.parse(data.toString()))));
    cleanups.push(async () => { child.child.kill('SIGKILL'); await bounded(child.settled, 3000, 'test peer reaping'); });
    child.child.stdin.write('acquire');
    return { ...child, ready };
  }
  if (row.mode === Mode.Environment) {
    const life = await acquire(); cleanups.push(() => life.cleanup());
    // The variable is in this process's environment and not in the one the caller gives.
    process.env[row.inheritedOnly] = 'from-the-runner';
    t.after(() => { delete process.env[row.inheritedOnly]; });
    const child = life.launch(process.execPath, [LIFECYCLE_CHILD, 'prints-env', '--names', [row.inheritedOnly, ...Object.keys(row.given), 'PEASANT_OBSERVATIONS_OWNER'].join(',')], { stdio: ['ignore', 'pipe', 'inherit'], env: row.given });
    const printed = await bounded(new Promise(done => child.child.stdout.once('data', data => done(JSON.parse(data.toString())))), 3000, 'test child environment');
    await bounded(child.done, 3000, 'test child exit');
    assert.deepEqual(printed, { [row.inheritedOnly]: null, ...row.given, PEASANT_OBSERVATIONS_OWNER: life.identity.owner });
    return;
  }
  if (row.mode === 'forced' || row.mode === 'timeout' || row.mode === 'missing') {
    const life = await acquire(); cleanups.push(() => life.cleanup());
    const immutable = readFileSync(join(directory, 'owner.json'), 'utf8');
    const child = row.mode === 'missing'
      ? life.launch('/no-such-peasant-journey-command', [], { stdio: 'ignore' })
      : life.launch(process.execPath, [LIFECYCLE_CHILD, 'ignores-term', '--exit-after-ms', '20000', '--status', '3'], { stdio: ['ignore', 'pipe', 'inherit'] });
    if (row.mode !== 'missing') await bounded(new Promise(done => child.child.stdout.once('data', done)), 3000, 'test child readiness');
    else await assert.rejects(child.done);
    if (row.mode === 'timeout') await assert.rejects(bounded(child.done, 50, 'test compile deadline'), /test compile deadline exceeded/);
    assert.equal(readFileSync(join(directory, 'owner.json'), 'utf8'), immutable);
    let settlements = 0; void child.settled.then(() => settlements++);
    const cleaning = life.cleanup(); assert.equal(life.cleanup(), cleaning); await cleaning;
    assert.equal(settlements, 1); assert.equal(ownedGroups(life.identity.owner).size, 0);
    if (row.mode !== 'missing') assert.equal((await child.settled).signal, 'SIGKILL');
    assert.equal(existsSync(life.identity.stateRoot), false); assert.equal(existsSync(directory), false);
    assert.equal(existsSync(`${directory}.gate`), true);
    return;
  }
  const old = peer('orphan', row.mode === 'changed-temp' ? { TMPDIR: join(root, 'previous-shell-temp') } : {}); const oldIdentity = await bounded(old.ready, 3000, 'old owner readiness');
  old.child.kill('SIGKILL'); await bounded(old.settled, 3000, 'killed owner reaping');
  cleanups.push(async () => { const life = await acquire(); await life.cleanup(); });
  if (row.mode === 'stale' || row.mode === 'changed-temp') {
    const other = await acquireLifecycle(join(root, 'unrelated'), row); cleanups.push(() => other.cleanup());
    const child = other.launch(process.execPath, [LIFECYCLE_CHILD, 'waits', '--exit-after-ms', '15000'], { stdio: 'ignore' });
    const next = await acquire(); cleanups.push(() => next.cleanup());
    assert.equal(ownedGroups(oldIdentity.owner).size, 0); assert.equal(existsSync(oldIdentity.stateRoot), false);
    assert.equal(child.child.exitCode, null); await next.cleanup();
  } else {
    const a = peer(), b = peer();
    const result = await bounded(Promise.race([a.ready.then(identity => ({ winner: a, loser: b, identity })), b.ready.then(identity => ({ winner: b, loser: a, identity }))]), 5000, 'winner readiness');
    assert.equal((await bounded(result.loser.settled, 3000, 'loser reaping')).code, 2);
    assert.deepEqual(JSON.parse(readFileSync(join(directory, 'owner.json'), 'utf8')), result.identity);
    assert.equal(ownedGroups(oldIdentity.owner).size, 0);
    result.winner.child.stdin.end(); await bounded(result.winner.done, 3000, 'winner cleanup');
    assert.equal(existsSync(directory), false);
  }
});
