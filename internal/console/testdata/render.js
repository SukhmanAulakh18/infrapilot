'use strict';
// Runs web/app.js against a tiny fake DOM and canned API replies, then prints the
// text the page ended up showing. Usage: node render.js <fixtures.json> <page>
// The fixtures are real replies captured from the Go API by render_test.go, so a
// renamed field shows up here as "undefined" or a missing number.
const fs = require('fs'), vm = require('vm'), path = require('path');
const fixtures = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const page = process.argv[3];

class Node_ {
  constructor(tag) { this.tag = tag; this.children = []; this.attrs = {}; this.listeners = {}; this.style = {}; this.hidden = false; this.className = ''; this.value = ''; this.nodeType = 1; this.parent = null; this._text = null; }
  get firstChild() { return this.children[0] || null; }
  get tagName() { return this.tag.toUpperCase(); }
  get dataset() { const o = {}; for (const [k, v] of Object.entries(this.attrs)) if (k.startsWith('data-')) o[k.slice(5)] = v; return o; }
  get classList() { const s = this; return { add(c) { if (!s.className.split(' ').includes(c)) s.className = (s.className + ' ' + c).trim(); }, remove(c) { s.className = s.className.split(' ').filter((x) => x && x !== c).join(' '); }, contains(c) { return s.className.split(' ').includes(c); } }; }
  append(...kids) { for (const k of kids) { const n = typeof k === 'string' ? new Text_(k) : k; n.parent = this; this.children.push(n); } }
  appendChild(k) { this.append(k); return k; }
  removeChild(k) { this.children = this.children.filter((c) => c !== k); return k; }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === 'class') this.className = String(v); }
  removeAttribute(k) { delete this.attrs[k]; }
  addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); }
  focus() { doc.activeElement = this; }
  get textContent() { return this._text !== null ? this._text : this.children.map((c) => c.textContent).join(''); }
  set textContent(v) { this.children = []; this._text = String(v); }
  querySelector(sel) { const m = sel.match(/^\[([\w-]+)\]$/); let out = null; if (m) this.walk((n) => { if (!out && n !== this && n.attrs && m[1] in n.attrs) out = n; }); return out; }
  querySelectorAll(sel) { const m = sel.match(/^\[([\w-]+)\]$/), out = []; if (m) this.walk((n) => { if (n !== this && n.attrs && m[1] in n.attrs) out.push(n); }); return out; }
  scrollIntoView() {}
  walk(f) { f(this); for (const c of this.children) if (c.walk) c.walk(f); }
}
class Text_ { constructor(t) { this.nodeType = 3; this.data = t; this.parent = null; } get textContent() { return this.data; } }
const byId = {};
const doc = {
  activeElement: { tagName: 'BODY' }, hidden: false, title: '',
  body: new Node_('body'), documentElement: new Node_('html'),
  createElement: (t) => new Node_(t), createTextNode: (t) => new Text_(t),
  getElementById: (id) => byId[id] || (byId[id] = new Node_('div')),
  querySelector: () => null, addEventListener() {},
};
let hash = '';
const hashListeners = [];
const win = { addEventListener: (t, f) => { if (t === 'hashchange') hashListeners.push(f); } };
const calls = [];
async function fetchStub(url) {
  calls.push(url);
  const r = fixtures[url];
  if (!r) return { ok: false, status: 404, headers: { get: () => null }, json: async () => ({ message: 'no fixture for ' + url }) };
  return { ok: true, status: 200, headers: { get: () => null }, json: async () => r };
}
const ctx = { document: doc, window: win, fetch: fetchStub, URLSearchParams, Intl, Date, JSON, Math, String, Number, Object, Array, Promise, Error, RegExp, console,
  history: { replaceState: (_a, _b, h) => { hash = h; } }, clearInterval() {}, setInterval: () => 0, setTimeout, clearTimeout,
  localStorage: { getItem: () => null, setItem() {} }, matchMedia: () => ({ matches: false, addEventListener() {} }) };
Object.defineProperty(ctx, 'location', { get: () => ({ get hash() { return hash; }, set hash(v) { hash = v; hashListeners.forEach((f) => f()); } }) });
ctx.window.matchMedia = ctx.matchMedia;
vm.createContext(ctx);
vm.runInContext(fs.readFileSync(path.join(__dirname, '..', 'web', 'app.js'), 'utf8'), ctx);

const find = (root, pred) => { let out = null; root.walk((n) => { if (!out && pred(n)) out = n; }); return out; };
const settle = () => new Promise((r) => setImmediate(r));
(async () => {
  const main = doc.getElementById('main');
  const input = find(main, (n) => n.tag === 'input'), btn = find(main, (n) => n.tag === 'button' && n.textContent === 'Sign in');
  input.value = 'test-token';
  for (const f of btn.listeners.click || []) await f();
  await settle();
  const settleMore = async () => { for (let i = 0; i < 5; i++) await settle(); };
  const goto = async (h) => { hash = '#/' + h; hashListeners.forEach((f) => f()); await settleMore(); };
  const click = async (root, label) => { const b = find(root, (n) => n.tag === 'button' && n.textContent === label); if (!b) throw new Error('no button ' + label); for (const f of b.listeners.click || []) await f(); await settleMore(); };
  if (page === 'assistant-signout') {
    // one person asks something, leaves the tab and returns, then signs out; the next person must see nothing of it
    await goto('assistant');
    find(main, (n) => n.tag === 'textarea').value = 'SECRET-QUESTION-FROM-DANA';
    await click(main, 'Ask');
    const mid = main.textContent;
    await goto('requests'); await goto('assistant');
    const back = main.textContent;
    await click(doc.getElementById('who'), 'Sign out');
    const input2 = find(main, (n) => n.tag === 'input');
    input2.value = 'test-token-2';
    await click(main, 'Sign in');
    await goto('assistant');
    console.log(JSON.stringify({ text: main.textContent, mid, back, nav: doc.getElementById('nav').textContent, calls }));
    return;
  }
  if (page !== 'requests') await goto(page);
  await settleMore();
  console.log(JSON.stringify({ text: main.textContent, nav: doc.getElementById('nav').textContent, calls }));
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
