// The scripts of the site have no job of their own: here they are parsed, and their plain functions called.
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import test from 'node:test';
import { runInNewContext, Script } from 'node:vm';

const web = new URL('../internal/web/', import.meta.url);
const read = name => readFileSync(new URL(name, web), 'utf8');
const pick = (script, name) =>
  runInNewContext(`(${read(`static/${script}`).match(new RegExp(`^function ${name}\\([^]*?^}`, 'm'))[0]})`);

test('the scripts parse', () => {
  for (const name of ['site.js', 'simulate.js', 'try.js']) new Script(read(`static/${name}`), { filename: name });
});

test('ages and durations', () => {
  const age = pick('site.js', 'age'), s = 1000, m = 60 * s, h = 60 * m, d = 24 * h;
  for (const [ms, text] of [
    [-5 * s, '0s'], [59 * s, '59s'], [m, '1m 00s'], [m + 59 * s, '1m 55s'], [10 * m, '10m'], [h - s, '59m'],
    [h + 5 * m, '1h 05m'], [d, '1d 0h'], [9 * d + 23 * h, '9d 23h'], [10 * d, '10d'],
  ]) assert.equal(age(ms), text);
  const time = pick('try.js', 'time');
  for (const [ms, text] of [[0, '1 ms'], [94, '94 ms'], [95, '0.1 s'], [9940, '9.9 s'], [9950, '10 s'], [61000, '61 s']])
    assert.equal(time(ms), text);
});

test('the live demo knows the contracts by the names of the site', () => {
  const script = read('static/try.js'), names = read('../aa/names.go');
  const sponsors = script.match(/const sponsors = \[(.+?)\]/)[1].match(/0x\w{40}/g);
  assert.deepEqual(names.match(/0x\w{40}(?=": "SponsorPaymaster")/g).sort(), sponsors.sort());
  assert.ok(read('try.go').includes(script.match(/const replaceKeys = ("\w+")/)[1]));
});

test('the live demo knows the words of the bundler', () => {
  const words = [...read('static/try.js').matchAll(/if \(\/(.+?)\/\.test\(text\)/g)].map(m => m[1]);
  const go = ['', '../bundle/'].flatMap(dir => readdirSync(new URL(dir, web))
    .filter(name => /(?<!_test)\.go$/.test(name)).map(name => read(dir + name))).join('\n');
  assert.ok(words.length > 3);
  for (const w of words.flatMap(w => w.split('|'))) assert.match(go, new RegExp(w.replace('$', '"')));
});
