#!/usr/bin/env node
// Emit the web (npm) section of THIRD_PARTY_NOTICES to stdout.
//
// WHY: peasant embeds the built web dashboard (web/out) into the Go binary via
// //go:embed. That bundle compiles in npm packages (React, @peasant-labs/*, and
// their transitive deps), and bundling/minification strips their license files.
// The permissive licenses require their notices to travel with the binary, so
// this reproduces them; the top-level scripts/gen-third-party-notices.sh appends
// this section to the shipped THIRD_PARTY_NOTICES.
//
// HOW: enumerate the production dependency closure via `pnpm licenses list
// --prod --json` (a superset of what tree-shaking actually bundles — safe
// over-inclusion for attribution), read each package's actual license text from
// its installed path, and concatenate in a stable order. Reproducible: versions
// are pinned by pnpm-lock.yaml, license text is content-addressed in the store,
// output is sorted, no timestamps.
//
// CLASSIFICATION (the copyleft guard), mirroring the Go-side guard: each
// dependency is
//   - PERMISSIVE (incl. CC-BY attribution) -> reproduced in the notices section;
//   - RECIPROCAL (file-level copyleft: MPL-2.0, EPL-2.0) -> reproduced, and
//     listed with the upstream source location its license requires a binary
//     distributor to give. The Go-side guard allows the same class (go-licenses
//     "reciprocal"); a reciprocal package with no repository URL fails closed;
//   - WEAK COPYLEFT (LGPL) / STRONG COPYLEFT (GPL/AGPL/SSPL) / UNKNOWN /
//     UNLICENSED / a malformed expression -> FAIL CLOSED (exit 1). A future
//     such dependency must be removed, replaced, or (for a new comply-able
//     license) handled deliberately here.
//
// EXCLUSIONS: packages verified NOT present in this app's shipped bundle (see
// EXCLUDE below). peasant is Next output:'export' (client-only static), so the
// server-side image optimizer stack (sharp + its @img/* native libvips binaries,
// one of which is LGPL) never lands in web/out and is excluded from both the
// notices and the guard. Verified: no @img//sharp@/libvips markers in web/out.
//
// Requirements: run from web/ with node_modules installed (pnpm install).
import { execFileSync } from 'node:child_process';
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

// --- policy (documented, minimal) -----------------------------------------
// Packages absent from peasant's client-only static export (output:'export'
// ships no native binaries): the server-side image stack (sharp + its @img/*
// natives, one LGPL) and platform-specific native binaries such as @next/swc-*
// (Next's build-time SWC compiler). Excluding every platform-native package also
// keeps this file ARCHITECTURE-INDEPENDENT — pnpm licenses list reports only the
// installed platform's optional natives, so without this the committed file
// (generated on x64) would not match a CI regen on arm64.
const PLATFORM_NATIVE = /-(?:linux|darwin|win32|freebsd|android)-(?:x64|arm64|arm|ia32|s390x|ppc64le?|riscv64)(?:-\w+)?$/;
const EXCLUDE = (name) =>
  name === 'sharp' || name.startsWith('@img/') || PLATFORM_NATIVE.test(name);

// The app's own package is not a third-party notice. Derived from package.json
// so this generator ports to other web apps (e.g. the village frontend) without
// editing a hardcoded name.
const SELF = JSON.parse(
  readFileSync(new URL('../package.json', import.meta.url), 'utf8'),
).name;

const PERMISSIVE = new Set([
  'MIT', 'ISC', '0BSD', 'BSD-2-Clause', 'BSD-3-Clause', 'Apache-2.0',
  'CC0-1.0', 'CC-BY-4.0', 'Unlicense', 'Zlib', 'BlueOak-1.0.0',
  'Python-2.0', 'WTFPL', 'Artistic-2.0',
]);
// File-level (reciprocal) copyleft. Redistributing an unmodified copy in
// executable form requires the license text and telling recipients where the
// source is; the renderer adds both.
const RECIPROCAL = new Set(['MPL-2.0', 'EPL-2.0']);
// Weak copyleft (LGPL). Named so the refusal says what it found, but it fails
// closed exactly like strong copyleft: the Go-side guard
// (scripts/check-dep-licenses.sh) refuses "restricted" licenses, and the shipped
// binary carries permissive licenses only. Shipping an LGPL component would need
// a deliberate decision about the source offer it requires, not a generated one.
const WEAK_COPYLEFT = new Set([
  'LGPL-2.0-only', 'LGPL-2.0-or-later', 'LGPL-2.1-only', 'LGPL-2.1-or-later',
  'LGPL-3.0-only', 'LGPL-3.0-or-later',
]);
const STRONG_COPYLEFT = new Set([
  'GPL-2.0-only', 'GPL-2.0-or-later', 'GPL-3.0-only', 'GPL-3.0-or-later',
  'AGPL-3.0-only', 'AGPL-3.0-or-later', 'SSPL-1.0',
]);
// SPDX exceptions this guard recognizes after WITH. An exception only adds
// permissions, so `<id> WITH <exception>` takes the bucket of <id>; an exception
// outside this set is unrecognized text and fails closed.
const KNOWN_EXCEPTIONS = new Set(['LLVM-exception']);

// Buckets that may ship. Everything else fails the build closed.
export const SHIPPABLE = new Set(['PERMISSIVE', 'RECIPROCAL']);

// Packages whose package.json declares no usable license, vetted by reading the
// license file they ship. Keyed by name@version so an upgrade must be vetted
// again rather than inheriting the answer.
//   khroma@2.1.0 -- package.json has no "license" field (pnpm reports
//     "Unknown"); the shipped `license` file is the MIT text.
const VETTED_LICENSES = new Map([
  ['khroma@2.1.0', 'MIT'],
]);

// Classify one bare SPDX license id.
function classifyId(id) {
  if (PERMISSIVE.has(id)) return 'PERMISSIVE';
  if (RECIPROCAL.has(id)) return 'RECIPROCAL';
  if (WEAK_COPYLEFT.has(id)) return 'WEAK';
  if (STRONG_COPYLEFT.has(id)) return 'STRONG';
  return 'UNKNOWN';
}

// Restrictiveness order; higher = more restrictive.
const RANK = { PERMISSIVE: 0, RECIPROCAL: 1, WEAK: 2, STRONG: 3, UNKNOWN: 4 };
const mostPermissive = (a, b) => (RANK[b] < RANK[a] ? b : a); // OR: may choose the least restrictive
const mostRestrictive = (a, b) => (RANK[b] > RANK[a] ? b : a); // AND: must satisfy all

class MalformedExpression extends Error {}

// Classify an SPDX license expression into a bucket. The grammar is SPDX's:
//
//   expression := and-expr ( "OR" and-expr )*
//   and-expr   := term ( "AND" term )*
//   term       := "(" expression ")" | license-id [ "WITH" exception-id ]
//
// AND binds tighter than OR, so a paren'd OR inside an AND (e.g.
// "GPL-3.0-only AND (MIT OR Apache-2.0)") stays STRONG. Any grammar error -- a
// missing operand ("MIT OR"), an unbalanced paren ("MIT OR (GPL-3.0-only"), two
// ids with no operator, a dangling or unknown WITH exception -- makes the WHOLE
// expression UNKNOWN. A parse error never yields a partial answer, because OR
// would otherwise pick the permissive half of a broken expression.
export function classify(spdx) {
  if (typeof spdx !== 'string' || spdx.trim() === '') return 'UNKNOWN';
  const toks = spdx.replace(/([()])/g, ' $1 ').trim().split(/\s+/);
  let pos = 0;
  const peek = () => toks[pos];
  const isOperator = (t) => t === 'AND' || t === 'OR' || t === 'WITH' || t === '(' || t === ')';
  const expect = (cond) => { if (!cond) throw new MalformedExpression(); };

  function parseOr() {
    let v = parseAnd();
    while (peek() === 'OR') { pos += 1; v = mostPermissive(v, parseAnd()); }
    return v;
  }
  function parseAnd() {
    let v = parseTerm();
    while (peek() === 'AND') { pos += 1; v = mostRestrictive(v, parseTerm()); }
    return v;
  }
  function parseTerm() {
    const tk = peek();
    expect(tk !== undefined);
    if (tk === '(') {
      pos += 1;
      const v = parseOr();
      expect(peek() === ')');
      pos += 1;
      return v;
    }
    expect(!isOperator(tk));
    pos += 1;
    let v = classifyId(tk);
    if (peek() === 'WITH') {
      pos += 1;
      const exception = peek();
      expect(exception !== undefined && !isOperator(exception));
      pos += 1;
      if (!KNOWN_EXCEPTIONS.has(exception)) v = 'UNKNOWN';
    }
    return v;
  }

  try {
    const result = parseOr();
    expect(pos === toks.length);
    return result;
  } catch (err) {
    if (err instanceof MalformedExpression) return 'UNKNOWN';
    throw err;
  }
}

const LICENSE_FILE = /^(LICENSE|LICENCE|COPYING|NOTICE)/i;
function readLicenseText(dir) {
  let names;
  try {
    names = readdirSync(dir).filter(
      (n) => LICENSE_FILE.test(n) && !/\.(go|json|js|mjs|ts)$/i.test(n),
    ).sort();
  } catch {
    return [];
  }
  const out = [];
  for (const n of names) {
    try {
      const p = join(dir, n);
      if (statSync(p).isFile()) out.push({ name: n, text: readFileSync(p, 'utf8') });
    } catch { /* skip unreadable */ }
  }
  return out;
}

// A package that re-bundles other packages (victory-vendor ships d3 under
// lib-vendor/<name>/) can carry its notices only in those nested directories.
// Read them, two levels deep and never inside node_modules, when the package has
// no top-level license file. Each file is named by its path in the package.
function readNestedLicenseText(dir) {
  const out = [];
  const walk = (rel, depth) => {
    let entries;
    try {
      entries = readdirSync(join(dir, rel), { withFileTypes: true })
        .filter((e) => e.isDirectory() && e.name !== 'node_modules')
        .map((e) => e.name)
        .sort();
    } catch {
      return;
    }
    for (const name of entries) {
      const sub = rel ? `${rel}/${name}` : name;
      for (const f of readLicenseText(join(dir, sub))) out.push({ name: `${sub}/${f.name}`, text: f.text });
      if (depth > 1) walk(sub, depth - 1);
    }
  };
  walk('', 2);
  return out;
}

// The upstream repository a reciprocal package's source can be obtained from,
// read from its own package.json. Empty when it names none.
function sourceLocation(p) {
  try {
    const meta = JSON.parse(readFileSync(join(p.paths[0], 'package.json'), 'utf8'));
    const url = typeof meta.repository === 'string' ? meta.repository : meta.repository?.url;
    if (typeof url !== 'string') return '';
    return url.replace(/^git\+/, '').replace(/\.git$/, '');
  } catch {
    return '';
  }
}

// --- main -------------------------------------------------------------------
function main() {
// --- enumerate --------------------------------------------------------------
const raw = execFileSync('pnpm', ['licenses', 'list', '--prod', '--json'], {
  encoding: 'utf8', maxBuffer: 64 * 1024 * 1024,
});
const grouped = JSON.parse(raw);

const pkgs = [];
for (const entries of Object.values(grouped)) {
  for (const e of entries) {
    if (EXCLUDE(e.name)) continue;
    if (e.name === SELF) continue; // the app itself
    pkgs.push(e);
  }
}
pkgs.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));

// --- classify + fail closed -------------------------------------------------
const blocked = [];
for (const p of pkgs) {
  const vetted = VETTED_LICENSES.get(`${p.name}@${p.versions.join(',')}`);
  if (vetted) p.license = vetted;
  p.bucket = classify(p.license);
  if (p.bucket === 'RECIPROCAL') p.source = sourceLocation(p);
  if (!SHIPPABLE.has(p.bucket)) {
    blocked.push(`${p.name}@${p.versions.join(',')}  license=${p.license || '(none)'}  [${p.bucket}]`);
  } else if (p.bucket === 'RECIPROCAL' && !p.source) {
    blocked.push(`${p.name}@${p.versions.join(',')}  license=${p.license}  [RECIPROCAL without a repository URL to name as its source]`);
  }
}
if (blocked.length) {
  process.stderr.write(
    'gen-web-notices: disallowed or unclassifiable license in the bundled npm set.\n' +
    'Remove/replace the dependency, or (for a new comply-able license) handle it in gen-web-notices.mjs:\n  ' +
    blocked.join('\n  ') + '\n',
  );
  process.exit(1);
}

// --- render -----------------------------------------------------------------
// NOTE (porting to another web app, e.g. the village frontend): SELF (the app's
// own package) is read from package.json, and the sharp/@img EXCLUDE assumes a
// client-only static export. An app that ships server code (a standalone image)
// bundles sharp and must NOT exclude it — its LGPL then fails this guard closed
// until a source offer is deliberately decided. The header lines below say
// "web/out" and "browser"; adjust them for a server bundle.
const RULE = '='.repeat(80);
const out = [];
out.push('<!-- BEGIN GENERATED npm-web-notices -->');
out.push('THIRD-PARTY SOFTWARE NOTICES — WEB DASHBOARD (npm)');
out.push('');
out.push('The embedded web dashboard (web/out) bundles the npm packages below.');
out.push('This reproduces their license texts as their licenses require. The list');
out.push('includes every production dependency of the web app — more packages than');
out.push('the browser loads, which is safe for attribution. Generated from the pnpm');
out.push('lockfile; do not edit by hand (run: make third-party-notices).');
out.push('');

for (const p of pkgs) {
  // Collect license files across ALL installed paths (a multi-version package
  // installs more than one), de-duplicated by text so distinct notices are all
  // reproduced rather than only the first version's.
  const seenText = new Set();
  const files = [];
  for (const dir of p.paths) {
    for (const f of readLicenseText(dir)) {
      if (!seenText.has(f.text)) { seenText.add(f.text); files.push(f); }
    }
  }
  if (files.length === 0) {
    for (const dir of p.paths) {
      for (const f of readNestedLicenseText(dir)) {
        if (!seenText.has(f.text)) { seenText.add(f.text); files.push(f); }
      }
    }
  }
  if (files.length === 0) {
    // No license file shipped: fall back to the declared SPDX id + author.
    out.push(RULE);
    out.push(`Package: ${p.name}@${p.versions.join(',')}`);
    out.push(`License: ${p.license}${p.author ? '  (' + p.author + ')' : ''}`);
    out.push('No license file is distributed with this package; the license above');
    out.push('is the identifier declared in its package.json.');
    out.push(RULE);
    out.push('');
    continue;
  }
  for (const f of files) {
    out.push(RULE);
    out.push(`Package: ${p.name}@${p.versions.join(',')}`);
    out.push(`File:    ${f.name}`);
    out.push(RULE);
    out.push(f.text.replace(/\s+$/, ''));
    out.push('');
  }
  // Carry a bundled @peasant-labs/* package's own third-party notices (e.g.
  // fairtrade reproduces the Pi brand-mark attribution) — redistributed too.
  if (p.name.startsWith('@peasant-labs/')) {
    let carried = false;
    for (const dir of p.paths) {
      for (const n of ['THIRD_PARTY_NOTICES.md', 'THIRD_PARTY_NOTICES']) {
        try {
          const text = readFileSync(join(dir, n), 'utf8');
          out.push(RULE);
          out.push(`Package: ${p.name}@${p.versions.join(',')} — bundled ${n}`);
          out.push(RULE);
          out.push(text.replace(/\s+$/, ''));
          out.push('');
          carried = true;
          break;
        } catch { /* none */ }
      }
      if (carried) break;
    }
  }
}

const reciprocal = pkgs.filter((p) => p.bucket === 'RECIPROCAL');
if (reciprocal.length) {
  out.push(RULE);
  out.push('RECIPROCAL (FILE-LEVEL COPYLEFT) COMPONENTS — SOURCE CODE');
  out.push(RULE);
  out.push('The components below are covered by a file-level copyleft license whose');
  out.push('text is reproduced above. They are redistributed unmodified, in minified');
  out.push('form, inside the embedded web dashboard. Their source code is available');
  out.push('from each project, at the version listed:');
  out.push('');
  for (const p of reciprocal) {
    out.push(`- ${p.name}@${p.versions.join(',')} — ${p.license} — ${p.source}`);
  }
  out.push('');
}

out.push('<!-- END GENERATED npm-web-notices -->');

process.stdout.write(out.join('\n'));
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  main();
}
