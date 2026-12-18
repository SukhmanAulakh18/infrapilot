'use strict';
// Safety rules for this file: no innerHTML, no eval, no inline handlers, no
// storage. Every value from the API is set with textContent, so a hostile
// resource name cannot become markup. The CSP enforces the same rules, and it
// also blocks inline style attributes, so dynamic widths go through the CSSOM.
(function () {
  const $ = (id) => document.getElementById(id);
  let token = null; // memory only: reload signs you out
  let me = null;
  let demo = null; // the made-up people, when the server is a sandbox (DEMO_MODE=1); null on a real deployment
  let timer = null;
  let prefill = null; // a spec the assistant proposed, waiting to be reviewed on the New request page (memory only)
  let chat = []; // the assistant conversation (memory only, gone on reload)
  let secret = null; // a password just issued, {id, c}: memory only, shown until dismissed, never stored or fetched again
  let proposals = []; // the proposals in the assistant's latest reply

  // ---------- tiny DOM helper ----------
  function h(tag, props, ...kids) {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(props || {})) {
      if (v === undefined || v === null || v === false) continue;
      if (k === 'text') e.textContent = v;
      else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
      else if (k === 'class') e.className = v;
      else e.setAttribute(k, v === true ? '' : v);
    }
    for (const kid of kids.flat(2)) if (kid !== null && kid !== undefined && kid !== false) e.append(kid.nodeType ? kid : document.createTextNode(String(kid)));
    return e;
  }
  const clear = (n) => { while (n.firstChild) n.removeChild(n.firstChild); return n; };
  // DOM append() turns null into the text "null"; h() skips it. Use put() for lists that may hold nulls.
  const put = (n, ...kids) => { n.append(...kids.flat(2).filter((x) => x !== null && x !== undefined && x !== false)); return n; };
  const say = (t) => { $('live').textContent = t; };
  const label = (s) => String(s).replaceAll('_', ' ');
  const statusClass = { approved: 'ok', repaired: 'ok', pending_approval: 'wait', expired: 'bad', declined: 'bad', apply_failed: 'bad', repair_failed: 'bad', adopted: 'ok', adopt_failed: 'bad', retired: 'ok', retire_failed: 'bad' };
  const chip = (s) => h('span', { class: 'chip ' + (statusClass[s] || ''), text: label(s) });
  const rel = (iso) => {
    const d = (new Date(iso) - Date.now()) / 1000, a = Math.abs(d), f = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' });
    if (a < 90) return f.format(Math.round(d), 'second');
    if (a < 5400) return f.format(Math.round(d / 60), 'minute');
    if (a < 129600) return f.format(Math.round(d / 3600), 'hour');
    return f.format(Math.round(d / 86400), 'day');
  };
  const when = (iso) => h('time', { datetime: iso, title: new Date(iso).toISOString(), text: rel(iso) });

  // ---------- state in the URL ----------
  const route = () => { const [p, q] = location.hash.replace(/^#\/?/, '').split('?'); return { path: p || 'requests', q: new URLSearchParams(q || '') }; };
  const setQuery = (path, params) => { const q = params.toString(); history.replaceState(null, '', '#/' + path + (q ? '?' + q : '')); };
  const go = (path) => { location.hash = '#/' + path; };

  // ---------- network ----------
  async function api(path, opts = {}) {
    const res = await fetch(path, { method: opts.method || 'GET', headers: { Authorization: 'Bearer ' + token, ...(opts.body ? { 'Content-Type': 'application/json' } : {}) }, body: opts.body, cache: 'no-store', credentials: 'omit' });
    let body = null;
    try { body = await res.json(); } catch (_) { /* empty body */ }
    if (res.status === 401) { signOut('Your token was rejected or has expired. Sign in again.'); throw new Error('unauthenticated'); }
    return { ok: res.ok, status: res.status, body, truncated: res.headers.get('X-Truncated') === 'true' };
  }
  const errText = (r) => {
    const b = r.body || {};
    if (b.error === 'policy_denied') return 'Blocked by policy: ' + ((b.decision && b.decision.violations) || []).map((v) => v.code).join(', ');
    if (r.status === 403) return 'You are not allowed to do that.';
    if (r.status === 404) return 'Not found.';
    if (r.status === 409) return b.message || 'That conflicts with the current state.';
    if (r.status === 429) return 'Rate limited. Wait a moment and retry.';
    return b.message || 'Request failed (' + r.status + ').';
  };

  // ---------- region states ----------
  const skeleton = (n = 6) => h('div', { class: 'skel', 'aria-hidden': 'true' }, Array.from({ length: n }, () => h('i')));
  const emptyState = (title, text, action) => h('div', { class: 'state' }, h('strong', { text: title }), text, action || null);
  const errorState = (r, retry) => h('div', { class: 'state', role: 'alert' }, h('strong', { text: 'This did not load' }), errText(r), h('button', { text: 'Try again', onclick: retry }));

  // ---------- shell ----------
  // ---------- what this is, in plain words (sign-in page and the How it works tab) ----------
  const howSteps = [
    ['Ask', 'Someone submits a request, or an AI agent proposes one.'],
    ['Check', 'Naming rules, size limits, your team’s quota and room in the shared cluster are checked straight away.'],
    ['Approve', 'One person approves in dev. Two different people approve in production. An AI agent can never approve.'],
    ['Apply', 'A single leader process makes the approved change, and later repairs drift if approved.'],
    ['Record', 'Every step goes into an audit log that shows if anyone changes it afterwards.'],
  ];
  const whoAreYou = [
    ['Developer', 'tenant-developer', 'Ask for resources for your team. You see only your team’s requests.'],
    ['Approver', 'platform-approver', 'Approve other people’s requests. You can never approve your own.'],
    ['Auditor', 'auditor', 'Read the audit log and check that it has not been changed.'],
  ];
  function explainer() {
    return h('div', { class: 'explain' },
      h('h2', { text: 'How a request travels' }),
      h('ol', { class: 'steps' }, howSteps.map(([t, d]) => h('li', {}, h('strong', { text: t }), h('span', { text: d })))),
      h('h2', { text: 'What you can do depends on your role' }),
      h('ul', { class: 'roles' }, whoAreYou.map(([t, role, d]) => h('li', {}, h('strong', { text: t }), h('span', { class: 'role', text: role }), h('span', { text: d })))));
  }
  const roleHints = {
    'tenant-developer': 'You can ask for Kafka, Elasticsearch, Redis and Kubernetes resources for your team. Someone else has to approve them.',
    'tenant-viewer': 'You can look at your team’s requests. You cannot create or approve any.',
    'tenant-admin': 'You can manage requests for your team. Someone else has to approve them.',
    'platform-approver': 'You can approve other people’s requests. One approval in dev, two different people in production.',
    'platform-operator': 'You can see the platform’s requests and capacity.',
    auditor: 'You can read the audit log and check that it has not been changed.',
    admin: 'You have every role. Approvals still need a second person.',
  };
  const roleHint = () => {
    if (me.kind !== 'human') return 'You are an agent. You can look up, plan and propose. Only people can approve.';
    return (me.roles || []).map((r) => roleHints[r]).filter(Boolean).join(' ') || 'This token has no roles, so you can see very little.';
  };

  // Theme: system (default), light or black. Kept in this browser only.
  const themeNames = { system: 'System', light: 'Light', dark: 'Black' };
  function applyTheme(next) {
    let t = 'system';
    try { if (next) localStorage.setItem('ip-theme', next); t = localStorage.getItem('ip-theme') || 'system'; } catch (e) { t = next || 'system'; }
    if (!themeNames[t]) t = 'system';
    if (t === 'system') document.documentElement.removeAttribute('data-theme'); else document.documentElement.setAttribute('data-theme', t);
    const b = $('theme');
    b.textContent = 'Theme: ' + themeNames[t];
    b.setAttribute('aria-label', 'Colour theme: ' + themeNames[t] + '. Activate to change.');
    b.onclick = () => applyTheme({ system: 'light', light: 'dark', dark: 'system' }[t]);
  }
  applyTheme();

  function forgetPerson() {
    briefCache.clear(); briefBusy.clear(); briefLive = null;
    chat = []; proposals = []; prefill = null; secret = null; // the next person on this tab must not see this person's conversation
  }

  // Sandbox only: sign in as a made-up person with no token. The server mints a short-lived one.
  async function enter(id, out) {
    let res;
    try { res = await fetch('/demo/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ persona: id }), cache: 'no-store' }); } catch (_) { res = null; }
    if (!res || !res.ok) {
      const m = res && res.status === 429 ? 'Lots of people are trying this at once. Wait a few seconds and try again.' : 'The sandbox could not sign you in.';
      if (out) clear(out).append(h('div', { class: 'msg bad', role: 'alert', text: m })); else $('live').textContent = m;
      return;
    }
    forgetPerson(); clearInterval(timer);
    token = (await res.json()).token;
    const r = await api('/v1/me');
    if (!r.ok) { token = null; return; }
    me = r.body; start();
  }

  function demoBar() {
    const bar = $('demobar');
    if (!demo || !me) { bar.hidden = true; return; }
    const cur = demo.find((p) => p.id === me.subject);
    const pick = h('select', { id: 'demo-who', 'aria-label': 'Switch to another person' }, ...demo.map((p) => h('option', { value: p.id, text: p.name + ', ' + p.role })));
    pick.value = cur ? cur.id : demo[0].id;
    pick.addEventListener('change', () => enter(pick.value));
    put(clear(bar), h('strong', { text: 'Demo sandbox' }), h('span', { text: ' Nothing here reaches a real cluster, and it resets when the server restarts.' }),
      cur ? h('span', { class: 'try', text: ' You are ' + cur.name + '. Try: ' + cur.try }) : null,
      h('span', { class: 'switch' }, h('label', { for: 'demo-who', text: 'Switch person' }), pick));
    bar.hidden = false;
  }

  function signOut(note) {
    token = null; me = null; clearInterval(timer);
    forgetPerson();
    $('demobar').hidden = true;
    document.body.classList.remove('shell');
    $('nav').hidden = true; $('who').hidden = true;
    renderSignIn(note);
  }

  function renderSignIn(note) {
    const input = h('input', { id: 'tok', type: 'password', autocomplete: 'off', spellcheck: 'false', 'aria-describedby': 'tokhelp' });
    const out = h('div');
    const submit = async () => {
      token = input.value.trim(); input.value = '';
      if (!token) { token = null; clear(out).append(h('div', { class: 'msg bad', role: 'alert', text: 'Paste your token first. It is the long string with two dots in it.' })); input.focus(); return; }
      clear(out).append(h('div', { class: 'msg', role: 'status', text: 'Checking your token…' }));
      try {
        const r = await api('/v1/me');
        if (!r.ok) { token = null; clear(out).append(h('div', { class: 'msg bad', role: 'alert', text: errText(r) })); return; }
        me = r.body; start();
      } catch (_) { token = null; clear(out).append(h('div', { class: 'msg bad', role: 'alert', text: 'Could not reach the server. Check your connection and try again.' })); }
    };
    input.addEventListener('keydown', (e) => { if (e.key === 'Enter') submit(); });
    const tokenForm = [
      h('p', { class: 'sub', text: 'Paste your token. It stays in this tab’s memory and is never saved; reloading signs you out.' }),
      note ? h('div', { class: 'msg warn', role: 'alert', text: note }) : null,
      h('div', { class: 'stack' }, h('div', {}, h('label', { for: 'tok', text: 'Token' }), input, h('p', { id: 'tokhelp', class: 'help', text: 'It is a long string of letters and numbers with two dots in it.' }))),
      h('div', { class: 'actions' }, h('button', { class: 'primary', onclick: submit, text: 'Sign in' })), out];
    if (demo) {
      // The sandbox leads with people to try, in the order that tells the story; the token form is a side door.
      const order = ['dana', 'pat', 'paul', 'ada', 'gia', 'olga'];
      const people = demo.slice().sort((a, b) => order.indexOf(a.id) - order.indexOf(b.id));
      const path = [['dana', 'Dana asks', 'Open a production request that needs two approvals.'], ['pat', 'Pat approves', 'One of two. The request stays pending.'], ['paul', 'Paul approves', 'The second person. It becomes approved.'], ['ada', 'Ada checks', 'Verify that the audit chain is intact.']];
      clear($('main')).append(h('div', { class: 'tryit' },
        h('section', { class: 'tryit-head' },
          h('h1', { text: 'Try InfraPilot as someone on the team' }),
          h('p', { class: 'lead', text: 'No account and no token. Pick a person below and you are in. Switch person from the top bar at any time: that is how you watch one person ask and two others approve.' }),
          note ? h('div', { class: 'msg warn', role: 'alert', text: note }) : null),
        h('ol', { class: 'tryit-path', 'aria-label': 'A five minute path' }, ...path.map((p) => h('li', {}, h('strong', { text: p[1] }), h('span', { text: p[2] })))),
        h('section', { class: 'tryit-people', 'aria-label': 'Choose a person' },
          ...people.map((p) => h('button', { class: 'pcard' + (p.id === 'dana' ? ' start' : ''), onclick: () => enter(p.id, out) },
            h('span', { class: 'pcard-avatar', 'aria-hidden': 'true', text: p.name.charAt(0) }),
            h('span', { class: 'pcard-who' }, h('strong', { text: p.name }), p.id === 'dana' ? h('span', { class: 'pcard-tag', text: 'Start here' }) : null),
            h('span', { class: 'role', text: p.role }),
            h('span', { class: 'help', text: p.blurb })))),
        out,
        h('details', { class: 'gettoken token-door' }, h('summary', { text: 'Have a token? Sign in with it instead' }), ...tokenForm,
          h('p', { class: 'help', text: 'To run InfraPilot on your own computer with a token for each person, use scripts/demo.sh in the project folder.' })),
        h('section', { class: 'ai-role', 'aria-label': 'Where AI helps' },
          h('h2', { text: 'Where AI helps, and where it does not' }),
          h('p', { class: 'sub', text: 'The use case: AI agents and assistants speed up asking, and people stay in charge of deciding. Nothing an AI says can create, approve or change infrastructure on its own. The drafting and summaries need a model key; the agent interface does not.' }),
          h('div', { class: 'ai-cols' },
            h('div', { class: 'ai-col' }, h('h3', { text: 'AI does' }), h('ul', {},
              h('li', { text: 'Turns plain words into a draft request that the platform then checks.' }),
              h('li', { text: 'Lets an AI agent propose a change through the API or MCP, as a named agent in the audit log.' }),
              h('li', { text: 'Puts a waiting approver’s facts into a short summary, and orders what to fix first when something drifts.' }))),
            h('div', { class: 'ai-col' }, h('h3', { text: 'AI never does' }), h('ul', {},
              h('li', { text: 'Approve a request. Only people approve, and two different people in production.' }),
              h('li', { text: 'Submit for you, apply a change, or retire anything.' }),
              h('li', { text: 'Decide policy, quota or capacity.' }))),
            h('div', { class: 'ai-col' }, h('h3', { text: 'Code decides' }), h('ul', {},
              h('li', { text: 'Naming and size rules, your team’s quota and the room in the shared cluster.' }),
              h('li', { text: 'Who may approve, and that nobody approves their own request.' }),
              h('li', { text: 'What the reconciler applies, and the audit chain that records it.' }))))),
        h('section', { class: 'explain', 'aria-label': 'How it works' }, explainer())));
      return;
    }
    clear($('main')).append(h('div', { class: 'welcome' },
      h('div', { class: 'intro' },
        h('h1', { text: 'Ask for shared infrastructure. People approve. A robot applies it.' }),
        h('p', { class: 'lead', text: 'InfraPilot lets teams and AI agents request Kafka topics, Elasticsearch indexes, Redis namespaces and Kubernetes namespaces. Every request is checked, approved by a person and recorded.' }),
        explainer()),
      h('section', { class: 'signin panel', 'aria-label': 'Sign in' }, h('div', { class: 'pad' },
        demo ? h('div', { class: 'stack personas' },
          h('h2', { text: 'Try it as someone' }),
          h('p', { class: 'sub', text: 'No token needed. This is a sandbox with sample requests; pick a person. You can switch at any time, which is how you see one person ask and two others approve.' }),
          ...demo.map((p) => h('button', { class: 'persona', onclick: () => enter(p.id, out) }, h('strong', { text: p.name }), h('span', { class: 'role', text: p.role }), h('span', { class: 'help', text: p.blurb }))),
          h('p', { class: 'help', text: 'Or paste a token below.' })) : null,
        h('h2', { text: demo ? 'Have a token?' : 'Sign in' }),
        h('p', { class: 'sub', text: 'Paste your token. It stays in this tab’s memory and is never saved; reloading signs you out.' }),
        note ? h('div', { class: 'msg warn', role: 'alert', text: note }) : null,
        h('div', { class: 'stack' }, h('div', {}, h('label', { for: 'tok', text: 'Token' }), input, h('p', { id: 'tokhelp', class: 'help', text: 'It is a long string of letters and numbers with two dots in it.' }))),
        h('div', { class: 'actions' }, h('button', { class: 'primary', onclick: submit, text: 'Sign in' })), out,
        h('details', { class: 'gettoken' }, h('summary', { text: 'I do not have a token' }),
          h('p', { text: 'Your company’s login system hands them out. Ask the platform team, or whoever runs InfraPilot.' }),
          h('p', { text: 'To try it on your own computer, run this in the project folder. It starts InfraPilot with sample requests and prints a token for each person:' }),
          h('code', { class: 'hash', text: 'scripts/demo.sh' }))))));
    input.focus();
  }

  function start() {
    const nav = clear($('nav')); nav.hidden = false;
    document.body.classList.add('shell');
    const item = (id, text) => h('button', { 'data-v': id, text, onclick: () => go(id) });
    put(nav, h('span', { class: 'group', text: 'Work' }), item('requests', 'Requests'), item('new', 'New request'), item('live', 'On the platforms'), me.assistant ? item('assistant', 'Assistant') : null);
    if (me.can_view_ops || me.can_read_audit) nav.append(h('span', { class: 'group', text: 'Govern' }));
    if (me.can_view_ops) nav.append(item('ops', 'Operations'));
    if (me.can_read_audit) nav.append(item('audit', 'Audit'));
    nav.append(h('span', { class: 'group', text: 'Learn' }), item('monitoring', 'Monitoring'), item('tour', 'Take the tour'), item('help', 'How it works'));
    const who = clear($('who')); who.hidden = false;
    who.append(...[h('strong', { text: me.subject }), h('span', { class: 'role', text: (me.roles || []).join(', ') || 'no roles' }), me.tenant ? h('span', { class: 'role', text: me.tenant }) : null,
      h('button', { class: 'quiet', text: 'Sign out', onclick: () => signOut() })].filter(Boolean));
    demoBar();
    if (!location.hash) location.hash = '#/requests';
    render();
  }

  window.addEventListener('hashchange', () => { if (me) render(); });
  document.addEventListener('keydown', (e) => {
    if (e.key === '/' && me && !/^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement.tagName)) { const s = document.querySelector('[data-search]'); if (s) { e.preventDefault(); s.focus(); } }
  });

  function render() {
    clearInterval(timer);
    const { path } = route();
    const v = ['requests', 'new', 'live', 'assistant', 'ops', 'audit', 'monitoring', 'tour', 'help'].includes(path) ? path : 'requests';
    if (v === 'assistant' && !me.assistant) return go('requests');
    if (v === 'audit' && !me.can_read_audit) return go('requests');
    if (v === 'ops' && !me.can_view_ops) return go('requests');
    for (const b of $('nav').children) v === b.dataset.v ? b.setAttribute('aria-current', 'page') : b.removeAttribute('aria-current');
    document.title = { requests: 'Requests', new: 'New request', live: 'On the platforms', assistant: 'Assistant', ops: 'Operations', audit: 'Audit', monitoring: 'Monitoring', tour: 'Tour', help: 'How it works' }[v] + ' | InfraPilot';
    ({ requests: viewRequests, new: viewNew, live: viewLive, assistant: viewAssistant, ops: viewOps, audit: viewAudit, monitoring: viewMonitoring, tour: viewTour, help: viewHelp })[v]();
  }

  // ---------- the journey: stages come from the server; this only draws them ----------
  const stateWord = { done: 'Done', current: 'Waiting here', blocked: 'Stopped', todo: 'Not reached', skipped: 'Not applicable' };
  const lifecycle = [
    { id: 'submitted', label: 'Submitted', state: 'todo', detail: 'by a person or an agent' },
    { id: 'checks', label: 'Policy, quota, capacity', state: 'todo', detail: 'checked before it is queued' },
    { id: 'approvals', label: 'Approvals', state: 'todo', detail: 'one human off production, two on it' },
    { id: 'approved', label: 'Approved', state: 'todo', detail: 'agents can propose, never approve' },
    { id: 'reconciler', label: 'Reconciler', state: 'todo', detail: 'one fenced leader applies it' },
  ];
  const planStages = [
    { id: 'policy', label: 'Policy', state: 'todo', detail: 'naming, limits, durability' },
    { id: 'quota', label: 'Quota', state: 'todo', detail: 'your tenant’s share' },
    { id: 'capacity', label: 'Capacity', state: 'todo', detail: 'room in the shared cluster' },
    { id: 'approvals', label: 'Approvals', state: 'todo', detail: 'humans must sign off' },
  ];
  function journey(into, title, note, stages) {
    clear(into).append(
      h('div', { class: 'journey-head' }, h('h2', { text: title }), h('span', { class: 'sub', text: note })),
      h('ol', { class: 'flow', 'aria-label': title }, stages.map((st) => h('li', { class: 'stage ' + st.state },
        h('span', { class: 'marker', 'aria-hidden': 'true' }),
        h('span', { class: 'label', text: st.label }), h('span', { class: 'st-word', text: stateWord[st.state] || st.state }),
        st.detail ? h('div', { class: 'detail', text: st.detail }) : null))));
  }

  // ---------- the quorum: one seat per required human ----------
  function quorum(r, big) {
    const have = (r.approvers || []).length, need = r.approvals_needed;
    return h('span', { class: 'quorum' + (big ? ' lg' : ''), role: 'img', 'aria-label': have + ' of ' + need + ' approvals' },
      Array.from({ length: need }, (_, i) => h('span', { class: 'seat' + (i < have ? ' signed' : '') })));
  }

  function viewHelp() {
    clear($('main')).append(h('section', { class: 'help-page' },
      h('h1', { text: 'How it works' }),
      h('p', { class: 'lead', text: 'InfraPilot is the one place to ask for Kafka, Elasticsearch, Redis and Kubernetes. Nothing changes until the right people have said yes.' }),
      explainer(),
      h('section', { class: 'card' }, h('h2', { text: 'What “applied” means' }),
        h('p', { class: 'sub', text: 'A Kafka topic and an Elasticsearch index template are created for real. A Redis namespace is registered, and your team can ask for a password for it on its request page: a real Redis user limited to your prefix. Kafka and Elasticsearch credentials are not created yet, so ask your platform team for access. Details: docs/APPLIED.md.' })),
      h('p', { class: 'help', text: 'You are ' + me.subject + '. ' + roleHint() })));
  }


  // ---------- a two-minute guided tour: every step is a button that does the real thing, nothing is faked ----------
  function viewTour() {
    const isHuman = me.kind === 'human';
    const roles = me.roles || [];
    const canAsk = !!me.tenant && (roles.includes('tenant-developer') || roles.includes('tenant-admin') || roles.includes('admin'));
    const canDecide = isHuman && (roles.includes('platform-approver') || roles.includes('tenant-admin') || roles.includes('admin'));
    const sample = (type) => { prefill = { text: JSON.stringify({ type, tenant: me.tenant, ...JSON.parse(JSON.stringify(templates[type]).replaceAll('{t}', me.tenant)) }, null, 2), type }; go('new'); };
    let n = 0; // steps are numbered in the order they are built, so a role that skips one still counts 1, 2, 3
    const step = (title, body, ...actions) => h('li', { class: 'card tour-step' }, h('span', { class: 'tour-n', 'aria-hidden': 'true', text: String(++n) }),
      h('div', {}, h('h2', { text: title }), h('p', { class: 'sub', text: body }), actions.length ? h('div', { class: 'actions' }, ...actions) : null));
    const steps = [
      step('Who you are here', roleHint()),
      canAsk ? step('Check a request before you send it', 'Pick a sample, change anything you like, then press Check plan. It runs the real rules, your team’s quota, the shared cluster’s room and the cost, and creates nothing.',
        h('button', { class: 'primary', text: 'Try a Redis sample', onclick: () => sample('redis_namespace') }),
        h('button', { text: 'A Kafka topic', onclick: () => sample('kafka_topic') }),
        h('button', { text: 'An Elasticsearch index', onclick: () => sample('es_index') }),
        h('button', { text: 'Try a Kubernetes sample', onclick: () => sample('k8s_namespace') })) : null,
      me.assistant ? step('Or just say what you need', 'Describe it in plain words. The assistant drafts a request and the platform checks it. It cannot submit or approve anything.', h('button', { text: 'Open the assistant', onclick: () => go('assistant') })) : null,
      step('Follow a request', 'Open any request to see where it stands, who has approved, and its history. Waiting requests have a brief for the approver with the facts that matter.', h('button', { text: 'Go to requests', onclick: () => go('requests') })),
      canDecide ? step('Decide', 'Production needs two different people, and you can never approve your own request. Read the brief, then approve or decline.', h('button', { text: 'See what is waiting', onclick: () => go('requests') })) : null,
      me.can_view_ops ? step('Watch the platform', 'Queue health and how full each shared pool is.', h('button', { text: 'Open operations', onclick: () => go('ops') })) : null,
      me.can_read_audit ? step('Check the record', 'Every step is in a log that shows if anyone changes it afterwards. Verify it here.', h('button', { text: 'Open the audit log', onclick: () => go('audit') })) : null,
    ].filter(Boolean);
    clear($('main')).append(h('section', { class: 'help-page' }, h('h1', { text: 'Take the tour' }),
      h('p', { class: 'lead', text: 'The shortest way to see what InfraPilot does. Each step opens the real thing for your role.' }),
      h('ol', { class: 'tour' }, ...steps),
      h('p', { class: 'help', text: 'Nothing here creates anything until you press Submit yourself.' })));
  }

  // ---------- overview cards (counts come from the list the page already loaded) ----------
  const statusOrder = ['approved', 'pending_approval', 'repaired', 'repair_failed', 'adopted', 'adopt_failed', 'retired', 'retire_failed', 'apply_failed', 'expired', 'declined'];
  function stackBar(items) {
    const parts = items.filter(([, n]) => n > 0);
    if (!parts.length) return [h('div', { class: 'stackbar empty', 'aria-hidden': 'true' }), null];
    const bar = h('div', { class: 'stackbar', role: 'img', 'aria-label': parts.map(([l, n]) => n + ' ' + l).join(', ') },
      parts.map(([, n], i) => { const seg = h('i', { class: 'seg s' + (i + 1) }); seg.style.flexGrow = String(n); return seg; }));
    const legend = h('ul', { class: 'legend' }, parts.map(([l, n], i) => h('li', {}, h('span', { class: 'dot s' + (i + 1), 'aria-hidden': 'true' }), l, h('b', { text: String(n) }))));
    return [bar, legend];
  }
  const levelText = { warning: 'over 80%', critical: 'over 90%', over: 'over quota' };
  const poolName = { kafka_gb: 'Kafka storage', es_gb: 'Elasticsearch', redis_gb: 'Redis memory', k8s_gb: 'Kubernetes memory' };
  function quotaCard(lines) {
    const pct = (l) => (l.quota_gb > 0 ? Math.round(100 * l.used_gb / l.quota_gb) : 0);
    const fullest = Math.max(0, ...lines.map(pct));
    return h('section', { class: 'card', 'aria-label': 'Your team’s room' },
      h('h2', { text: 'Your team’s room' }), h('p', { class: 'sub', text: 'How much of your quota is reserved?' }),
      h('div', { class: 'big' }, h('strong', { text: fullest + '%' }), h('span', { text: 'of the fullest quota' })),
      h('ul', { class: 'quotas' }, lines.map((l) => {
        const m = h('div', { class: 'meter ' + (l.level || 'ok'), role: 'img', 'aria-label': pct(l) + ' percent used' }, h('i'));
        m.firstChild.style.width = Math.min(pct(l), 100) + '%';
        return h('li', {}, h('div', { class: 'qrow' }, h('span', { text: poolName[l.resource] || l.resource }), h('span', { class: 'num', text: l.quota_gb > 0 ? l.used_gb + ' of ' + l.quota_gb + ' GB' : 'no quota set' }), l.level && l.level !== 'ok' ? h('span', { class: 'chip ' + (l.level === 'warning' ? 'wait' : 'bad'), text: levelText[l.level] }) : null), l.quota_gb > 0 ? m : null);
      })));
  }
  function overviewCards(rows, quota) {
    const count = (f) => rows.filter(f).length;
    const waiting = count((r) => r.status === 'pending_approval');
    const types = ['kafka_topic', 'es_index', 'redis_namespace', 'k8s_namespace'];
    return [
      h('section', { class: 'card', 'aria-label': 'Where requests stand' },
        h('h2', { text: 'Where requests stand' }), h('p', { class: 'sub', text: 'How far along is the work?' }),
        h('div', { class: 'big' }, h('strong', { text: String(rows.length) }), h('span', { text: rows.length === 1 ? 'request' : 'requests' })),
        stackBar(statusOrder.map((s) => [label(s), count((r) => r.status === s)])),
        h('h3', { class: 'minor', text: 'Needs a person' }),
        waiting ? h('ul', { class: 'recent' }, rows.filter((r) => r.status === 'pending_approval').slice(0, 3).map((r) => h('li', {}, h('div', {}, h('div', { class: 'name', text: r.spec.name }), h('div', { class: 'kind', text: 'by ' + r.requester + ', ' + r.spec.env })), quorum(r))))
          : h('p', { class: 'sub', text: 'Nothing is waiting for approval.' })),
      h('section', { class: 'card', 'aria-label': 'What is being asked for' },
        h('h2', { text: 'What is being asked for' }), h('p', { class: 'sub', text: 'Which resources are requested?' }),
        h('div', { class: 'big' }, h('strong', { text: String(waiting) }), h('span', { text: 'waiting for approval' })),
        stackBar(types.map((t) => [label(t), count((r) => r.spec.type === t)])),
        rows.length ? h('ul', { class: 'recent' }, rows.slice(0, 4).map((r) => h('li', {}, h('div', {}, h('div', { class: 'name', text: r.spec.name }), h('div', { class: 'kind', text: label(r.spec.type) + ', ' + r.spec.env })), chip(r.status)))) : null),
    ].concat(quota && quota.length ? [quotaCard(quota)] : []);
  }
  function quotaAlert(quota) {
    const hot = (quota || []).filter((l) => l.level && l.level !== 'ok');
    if (!hot.length) return null;
    const worst = hot.some((l) => l.level === 'over') ? 'over' : hot.some((l) => l.level === 'critical') ? 'critical' : 'warning';
    return h('div', { class: 'alertbar ' + worst, role: 'status' }, h('strong', { text: worst === 'over' ? 'Over quota. ' : 'Running low. ' }),
      hot.map((l) => (poolName[l.resource] || l.resource) + ' is at ' + l.used_pct + '% of your team’s quota').join('; ') + '. New requests that need it may be refused.');
  }

  // ---------- requests ----------
  async function viewRequests() {
    const { q } = route();
    const status = h('select', { id: 'f-status', class: 'fixed' }, ['all', 'pending_approval', 'approved', 'repaired', 'repair_failed', 'adopted', 'adopt_failed', 'retired', 'retire_failed', 'apply_failed', 'expired', 'declined'].map((s) => h('option', { value: s, text: s === 'all' ? 'All statuses' : label(s) })));
    const search = h('input', { id: 'f-q', type: 'search', 'data-search': '', placeholder: 'Name, tenant, requester or id', autocomplete: 'off' });
    status.value = q.get('status') || 'all'; search.value = q.get('q') || '';
    const list = h('div', {}), detail = h('aside', { 'aria-label': 'Request detail' });
    const path = h('section', { class: 'panel journey', 'aria-label': 'Journey' });
    const overview = h('div', { class: 'overview' });
    const note = h('p', { class: 'sub', 'aria-live': 'polite' });
    let rows = null, selected = q.get('id');

    const sync = () => { const p = new URLSearchParams(); if (status.value !== 'all') p.set('status', status.value); if (search.value.trim()) p.set('q', search.value.trim()); if (selected) p.set('id', selected); setQuery('requests', p); };
    const draw = () => {
      clear(list);
      if (rows === null) { list.append(skeleton()); return; }
      const n = search.value.trim().toLowerCase();
      const vis = rows.filter((r) => (status.value === 'all' || r.status === status.value) && (!n || [r.id, r.tenant, r.requester, r.spec.name].join(' ').toLowerCase().includes(n)));
      if (!vis.length) {
        list.append(rows.length ? emptyState('Nothing matches', 'Try a different status or search.', h('button', { text: 'Clear filters', onclick: () => { status.value = 'all'; search.value = ''; sync(); draw(); } }))
          : emptyState('No requests yet', 'Requests appear here once someone submits one.', h('div', { class: 'actions' }, h('button', { class: 'primary', text: 'Create the first request', onclick: () => go('new') }), h('button', { text: 'Take the tour', onclick: () => go('tour') }))));
        return;
      }
      list.append(h('div', { class: 'tablewrap' }, h('table', {}, h('caption', { class: 'sr', text: 'Requests, newest first' }),
        h('thead', {}, h('tr', {}, ['Resource', 'Env', 'Status', 'Approvals', 'Requester', 'Created'].map((t) => h('th', { scope: 'col', text: t })))),
        h('tbody', {}, vis.map((r) => h('tr', { 'data-row': '', tabindex: '0', 'aria-selected': String(selected === r.id), onclick: () => pick(r.id), onkeydown: (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); pick(r.id); } } },
          h('td', {}, h('div', { class: 'name', text: r.spec.name }), h('div', { class: 'kind', text: label(r.spec.type) + (r.adopt ? ', adoption' : r.repair_of ? ', repair' : r.retire_of ? ', retirement' : '') })),
          h('td', {}, h('span', { class: 'chip ' + (r.spec.env === 'prod' ? 'prod' : ''), text: r.spec.env })),
          h('td', {}, chip(r.status)),
          h('td', {}, quorum(r)),
          h('td', { text: r.requester }), h('td', {}, when(r.created))))))));
    };
    const pick = (id) => { selected = id; sync(); draw(); drawDetail(); };
    const drawDetail = (keep) => {
      const r = rows && rows.find((x) => x.id === selected);
      renderDetail(r, detail, load, keep);
      if (r) journey(path, r.spec.name, 'where this request stands', r.flow); else journey(path, 'How every request travels', 'select a request to see where it is', lifecycle);
    };
    const load = async (quiet) => {
      if (!quiet) { rows = null; draw(); }
      const [r, qr] = await Promise.all([api('/v1/requests'), api('/v1/quota')]);
      if (!r.ok) { clear(list).append(errorState(r, () => load())); return; }
      rows = r.body; clear(overview).append(...[quotaAlert(qr.ok ? qr.body : [])].filter(Boolean), ...overviewCards(rows, qr.ok ? qr.body : [])); note.textContent = r.truncated ? 'Showing the newest ' + rows.length + ' requests. Older ones are not listed.' : ''; draw(); drawDetail(true); say(rows.length + ' requests');
    };
    status.addEventListener('change', () => { sync(); draw(); }); search.addEventListener('input', () => { sync(); draw(); });
    clear($('main')).append(
      h('div', { class: 'page-head' }, h('div', {}, h('h1', { text: 'Requests' }), h('p', { class: 'sub', text: (me.can_read_audit || !me.tenant ? 'Every tenant. ' : 'Your team. ') + roleHint() + ' Updates every 15 seconds.' })),
        h('button', { text: 'Refresh', onclick: () => load(true) })),
      h('div', { class: 'bar' }, h('div', {}, h('label', { for: 'f-status', text: 'Status' }), status), h('div', { class: 'grow' }, h('label', { for: 'f-q', text: 'Search' }), search)), note,
      overview, path, h('div', { class: 'split' }, h('div', { class: 'panel' }, list), detail));
    drawDetail();
    await load();
    timer = setInterval(() => { if (!document.hidden) load(true).catch(() => {}); }, 15000);
  }

  function renderDetail(r, into, reload, keep) {
    const prior = keep ? into.querySelector('[data-msg]') : null;
    const histWasOpen = keep && !!into.querySelector('[data-hist][open]'); // polling redraws this panel; keep History open
    const briefWasOpen = keep && !!into.querySelector('[data-brief][open]');
    clear(into);
    if (!r) { into.append(h('div', { class: 'panel' }, emptyState('Select a request', 'Its approval trail and actions show here.'))); return; }
    const msg = prior || h('div', { 'data-msg': '' });
    const run = (text, cls, fn) => confirmButton(text, cls, async () => {
      const res = await fn();
      clear(msg); msg.className = 'msg ' + (res.ok ? 'ok' : 'bad'); msg.setAttribute('role', 'alert');
      msg.textContent = res.ok ? text + ': done.' : errText(res);
      await reload(true);
    });
    const post = (suffix) => api('/v1/requests/' + encodeURIComponent(r.id) + suffix, { method: 'POST' });
    const canApprove = r.status === 'pending_approval' && me.kind === 'human' && r.requester !== me.subject && !(r.approvers || []).includes(me.subject);
    const canDecline = r.status === 'pending_approval' && (r.requester === me.subject || canApprove);
    const canRepair = ['approved', 'repaired', 'repair_failed'].includes(r.status) && !r.repair_of && !r.retire_of;
    const have = (r.approvers || []).length;
    const spec = Object.entries(r.spec).filter(([, v]) => v !== '' && v !== 0 && v !== null && !(Array.isArray(v) && !v.length));
    const trail = h('ol', { class: 'trail' },
      h('li', { class: 'person' }, h('span', { class: 'who-line' }, h('span', { class: 'person-name', text: r.requester }), ' requested this'), h('span', { class: 'when' }, when(r.created))),
      (r.approvers || []).map((a) => h('li', { class: 'person' }, h('span', { class: 'who-line' }, h('span', { class: 'person-name', text: a }), ' approved'))),
      r.status === 'pending_approval' ? Array.from({ length: Math.max(r.approvals_needed - have, 0) }, () => h('li', { class: 'open' }, h('span', { class: 'sub', text: 'Waiting for a human approver' }))) : null,
      r.status === 'pending_approval' ? h('li', {}, h('span', { class: 'who-line', text: 'Approval window closes' }), h('span', { class: 'when' }, when(r.expires))) : null);
    const histBody = h('div', { 'aria-live': 'polite' });
    const hist = h('details', { 'data-hist': '' }, h('summary', { text: 'History' }), histBody);
    let histLoaded = false;
    const loadHistory = async () => {
      if (!hist.open || histLoaded) return;
      histLoaded = true; clear(histBody).append(skeleton(3));
      let res;
      try { res = await api('/v1/requests/' + encodeURIComponent(r.id) + '/history'); } catch (_) { return; }
      clear(histBody);
      if (!res.ok) { histLoaded = false; histBody.append(errorState(res, loadHistory)); return; }
      if (!res.body.length) { histBody.append(h('p', { class: 'help', text: 'Nothing recorded yet.' })); return; }
      histBody.append(h('ol', { class: 'trail' }, res.body.map((e) => h('li', { class: 'person' },
        h('span', { class: 'who-line' }, h('span', { class: 'person-name', text: e.actor }), ' ' + e.action.replace(/[._]/g, ' ') + (e.outcome === 'deny' ? ' (refused)' : '') + (e.detail ? ': ' + e.detail : '')),
        h('span', { class: 'when' }, when(e.ts))))));
    };
    hist.addEventListener('toggle', loadHistory);
    if (histWasOpen) hist.open = true;
    into.append(h('section', { class: 'panel detail' }, h('div', { class: 'pad' },
      h('div', { class: 'page-head' }, h('div', {}, h('h2', { text: r.spec.name }), h('div', { class: 'id mono', text: r.id })), chip(r.status)),
      h('div', {}, quorum(r, true), h('span', { class: 'quorum-label', text: have + ' of ' + r.approvals_needed + ' human approvals' })),
      trail,
      briefPanel(r, briefWasOpen),
      hist,
      h('details', {}, h('summary', { text: 'Spec' }), h('dl', { class: 'spec' }, spec.map(([k, v]) => [h('dt', { text: k }), h('dd', { text: Array.isArray(v) ? v.join(', ') : String(v) })]))),
      r.adopt ? h('p', { class: 'help', text: 'Takes over the existing resource from request ' + r.repair_of + '. Approving it changes nothing on the platform: it only records that InfraPilot now manages it.' }) : r.repair_of ? h('p', { class: 'help', text: 'Repairs request ' + r.repair_of }) : null,
      r.retire_of ? h('div', { class: 'viol' }, h('b', { text: 'This asks to delete a resource' }), h('div', { text: 'It retires the resource approved in ' + r.retire_of + '. Nothing is deleted until the approvals are in and the reconciler runs.' })) : null,
      accessPanel(r),
      retirePanel(r, reload),
      h('div', { class: 'actions' },
        canApprove ? run('Approve', 'primary', () => post('/approve')) : null,
        canDecline ? run(r.requester === me.subject ? 'Withdraw' : 'Decline', '', () => post('/decline')) : null,
        canRepair ? run('Request repair', '', () => post('/repair')) : null),
      r.status === 'pending_approval' && r.requester === me.subject ? h('p', { class: 'help', text: 'You requested this, so someone else must approve it.' }) : null,
      r.status === 'pending_approval' && me.kind !== 'human' ? h('p', { class: 'help', text: 'Only humans can approve. Agents may propose.' }) : null,
      msg)));
  }


  // Retiring is the reverse of asking, and as serious: the panel shows what it deletes and what it
  // leaves behind (from the server's dry run), and the person must type the resource's name.
  // Access to a Redis namespace. The password is made by the server when asked, shown here once, and never kept:
  // only its hash is stored, and the platform turns that into a Redis user limited to the approved prefix.
  const accessWord = { none: 'No password has been issued.', pending: 'A password was issued. The platform is putting it in place; this takes a moment.', ready: 'A password is in place.' };
  function accessPanel(r) {
    const mine = me.kind === 'human' && me.tenant && me.tenant === r.tenant && (me.roles || []).some((x) => x === 'tenant-developer' || x === 'tenant-admin' || x === 'admin');
    if (r.spec.type !== 'redis_namespace' || r.status !== 'approved' || r.repair_of || r.retire_of || !mine) return null;
    const body = h('div', { class: 'stack' });
    const det = h('details', { 'data-access': '' }, h('summary', { text: 'Connect to this namespace' }), body);
    if (secret && secret.id === r.id) det.open = true;
    const draw = (info) => {
      const out = h('div', { 'aria-live': 'polite' });
      const field = (k, v) => h('div', { class: 'field-row' }, h('span', { class: 'sub', text: k }), h('code', { class: 'mono', text: v }));
      const issue = h('button', { class: secret ? 'secondary' : 'primary', text: info.state === 'none' ? 'Get a password' : 'Replace the password', onclick: async () => {
        issue.disabled = true;
        const res = await api('/v1/requests/' + encodeURIComponent(r.id) + '/access', { method: 'POST' });
        if (!res.ok) { issue.disabled = false; clear(out).append(h('div', { class: 'msg bad', role: 'alert', text: errText(res) })); return; }
        secret = { id: r.id, c: res.body };
        load();
      } });
      put(clear(body),
        h('p', { class: 'sub', text: accessWord[info.state] || '' }),
        h('p', { class: 'help', text: 'The user can read and write keys that start with ' + info.key_pattern + ' and nothing else. It cannot run dangerous commands. Replacing the password stops the old one working once the platform has applied the new one.' }),
        secret && secret.id === r.id ? h('div', { class: 'viol' },
          h('b', { text: 'Copy this password now. It is shown once and not stored.' }),
          field('User', secret.c.username), field('Password', secret.c.password), field('Keys', secret.c.key_pattern),
          h('div', { class: 'actions' },
            h('button', { text: 'Copy password', onclick: async (e) => { try { await navigator.clipboard.writeText(secret.c.password); e.target.textContent = 'Copied'; } catch (_) { e.target.textContent = 'Select and copy it by hand'; } } }),
            h('button', { class: 'quiet', text: 'I have saved it', onclick: () => { secret = null; load(); } }))) : null,
        h('div', { class: 'actions' }, issue), out);
    };
    const load = async () => {
      const res = await api('/v1/requests/' + encodeURIComponent(r.id) + '/access');
      if (!res.ok) { clear(body).append(errorState(res, load)); return; }
      draw(res.body);
    };
    det.addEventListener('toggle', () => { if (det.open && !body.childNodes.length) { body.append(skeleton(2)); load(); } });
    if (det.open) { body.append(skeleton(2)); load(); }
    return det;
  }

  function retirePanel(r, reload) {
    const mine = me.tenant && me.tenant === r.tenant && (me.roles || []).some((x) => x === 'tenant-developer' || x === 'tenant-admin' || x === 'admin');
    if (r.status !== 'approved' || r.repair_of || r.retire_of || !mine) return null;
    const body = h('div', { class: 'stack' });
    const det = h('details', { 'data-retire': '' }, h('summary', { text: 'Retire this resource' }), body);
    let loaded = false;
    const load = async () => {
      if (!det.open || loaded) return;
      loaded = true; clear(body).append(skeleton(3));
      let res; try { res = await api('/v1/requests/' + encodeURIComponent(r.id) + '/retire-plan'); } catch (_) { return; }
      clear(body);
      if (!res.ok) { loaded = false; body.append(errorState(res, load)); return; }
      const pl = res.body;
      const confirm = h('input', { id: 'retire-confirm', type: 'text', autocomplete: 'off', spellcheck: 'false', 'aria-describedby': 'retire-help' });
      const out = h('div', { 'aria-live': 'polite' });
      const go_ = h('button', { class: 'danger', text: 'Ask to retire', disabled: true, onclick: async () => {
        go_.disabled = true;
        const rr = await api('/v1/requests/' + encodeURIComponent(r.id) + '/retire', { method: 'POST', body: JSON.stringify({ confirm_name: confirm.value }) });
        if (!rr.ok) { clear(out).append(h('div', { class: 'msg bad', role: 'alert', text: errText(rr) })); go_.disabled = confirm.value !== pl.name; return; }
        location.hash = '#/requests?id=' + encodeURIComponent(rr.body.id);
        await reload(true);
      } });
      confirm.addEventListener('input', () => { go_.disabled = confirm.value !== pl.name || !!pl.blocked; });
      put(body,
        h('p', {}, h('strong', { text: pl.effect })),
        pl.leaves_behind ? h('p', { class: 'help', text: 'Left behind: ' + pl.leaves_behind }) : null,
        pl.irreversible ? h('div', { class: 'viol' }, h('b', { text: 'This cannot be undone' }), h('div', { text: 'The data in it is deleted, and anything still using it will start to fail.' })) : null,
        h('p', { class: 'help', text: 'Frees ' + pl.frees_gb + ' GB of ' + (pl.frees_pool || 'shared') + ' capacity, about $' + pl.saves_monthly_showback.toFixed(2) + ' a month in showback. It needs ' + pl.required_approvals + ' human approval' + (pl.required_approvals === 1 ? '' : 's') + (pl.env === 'prod' ? ', and the requester cannot be one of them.' : '.') }),
        pl.blocked ? h('div', { class: 'msg warn', role: 'alert', text: 'Not now: ' + pl.blocked }) : h('div', {},
          h('label', { for: 'retire-confirm', text: 'Type ' + pl.name + ' to confirm' }), confirm,
          h('p', { id: 'retire-help', class: 'help', text: 'Asking deletes nothing. People still have to approve it.' }),
          h('div', { class: 'actions' }, go_)), out);
    };
    det.addEventListener('toggle', load);
    return det;
  }

  // What an approver needs in front of them. The facts and flags are computed by the platform and
  // always shown; a written summary is optional, comes from the assistant, and is labelled as such.
  // The panel is redrawn every 15 seconds while the list refreshes, and a written summary can take
  // half a minute, so what was fetched and what is still in flight live outside the panel.
  const briefCache = new Map(), briefBusy = new Set();
  let briefLive = null;
  function briefPanel(r, wasOpen) {
    if (r.status !== 'pending_approval') return null;
    const key = r.id + ':' + r.status + ':' + (r.approvers || []).length;
    const body = h('div', { class: 'stack' });
    briefLive = { key, draw: null };
    const det = h('details', { 'data-brief': '' }, h('summary', { text: 'Brief for the approver' }), body);
    const draw = (b) => {
      clear(body);
      body.append(...[
        h('p', { text: b.headline }),
        h('ul', { class: 'facts' }, ...(b.facts || []).map((f) => h('li', { text: f }))),
        ...(b.flags || []).map((f) => h('div', { class: 'viol' }, h('b', { text: 'Look twice' }), h('div', { text: f }))),
        b.summary ? h('div', { class: 'summary' }, h('p', { text: b.summary }), h('p', { class: 'help', text: 'Written by the assistant from the facts above. Trust the facts, not this text.' })) : null,
        b.summary_note ? h('p', { class: 'help', text: b.summary_note }) : null,
        me.summaries && !b.summary ? h('button', { text: briefBusy.has(key) ? 'Writing…' : 'Write a plain-English summary', disabled: briefBusy.has(key), onclick: () => load(true) }) : null,
      ].filter(Boolean)); // append() would print a missing piece as the word "null"
    };
    const load = async (summary) => {
      if (summary) { briefBusy.add(key); if (briefLive && briefLive.key === key) briefLive.draw(briefCache.get(key)); }
      const res = await api('/v1/requests/' + encodeURIComponent(r.id) + '/brief' + (summary ? '?summary=1' : ''));
      briefBusy.delete(key);
      if (!res.ok) { if (briefLive && briefLive.key === key) { clear(briefLive.body); briefLive.body.append(h('div', { class: 'msg bad', role: 'alert', text: errText(res) })); } return; }
      briefCache.set(key, res.body);
      if (briefLive && briefLive.key === key) briefLive.draw(res.body);
    };
    briefLive.draw = draw; briefLive.body = body;
    det.addEventListener('toggle', () => { if (!det.open) return; if (briefCache.has(key)) draw(briefCache.get(key)); else load(false); });
    if (wasOpen) det.open = true;
    return det;
  }

  // First click arms the button for five seconds; the second performs the action.
  function confirmButton(text, cls, run) {
    const b = h('button', { class: cls, text });
    let armed = null;
    const reset = () => { armed = null; b.textContent = text; b.className = cls; };
    b.addEventListener('click', async () => {
      if (!armed) { b.textContent = 'Confirm: ' + text.toLowerCase(); b.className = 'danger'; armed = setTimeout(reset, 5000); return; }
      clearTimeout(armed); reset(); b.disabled = true; b.setAttribute('aria-busy', 'true');
      try { await run(); } finally { b.disabled = false; b.removeAttribute('aria-busy'); }
    });
    return b;
  }

  // ---------- assistant: a model turns plain words into a proposal; a person reviews and submits ----------
  function viewAssistant() {
    const thread = h('div', { class: 'thread', 'aria-live': 'polite', 'aria-label': 'Conversation' });
    const box = h('textarea', { id: 'a-in', class: 'ask', rows: '3', maxlength: '4000', placeholder: 'For example: a Kafka topic for order events, about 2 MB a second, kept a week.' });
    const send = h('button', { class: 'primary', text: 'Ask' });
    const status = h('p', { class: 'help', 'aria-live': 'polite' });
    const again = h('button', { text: 'Start over', hidden: true, onclick: () => { chat = []; proposals = []; viewAssistant(); } });
    const draw = () => {
      clear(thread); again.hidden = chat.length === 0;
      for (const m of chat) thread.append(h('div', { class: 'turn ' + m.role }, h('b', { text: m.role === 'user' ? 'You' : 'Assistant' }), h('p', { text: m.content })));
      for (const pr of proposals) {
        const d = pr.plan.decision;
        const spec = JSON.stringify(pr.spec, null, 2);
        thread.append(h('section', { class: 'panel proposal', 'aria-label': 'Proposed request' }, h('div', { class: 'pad stack' },
          h('div', { class: 'msg ' + (d.allowed ? 'ok' : 'bad'), role: 'status', text: d.allowed ? 'Passes policy. ' + pr.plan.required_approvals + ' human approval(s) needed.' : 'Blocked by policy.' }),
          ...(d.violations || []).map((v) => h('div', { class: 'viol' }, h('b', { text: v.code }), h('div', { text: v.message }), h('div', { class: 'fix', text: 'Fix: ' + v.fix }))),
          h('pre', { class: 'spec', text: spec }),
          pr.plan.monthly_cost_showback ? h('p', { class: 'help', text: 'Monthly showback, not billing: $' + pr.plan.monthly_cost_showback.Total.toFixed(2) }) : null,
          h('div', { class: 'actions' }, h('button', { class: 'primary', text: 'Review and submit', disabled: !d.allowed, onclick: () => { prefill = { text: spec, type: pr.spec.type }; go('new'); } })))));
      }
    };
    const ask = async () => {
      const text = box.value.trim(); if (!text) return;
      chat.push({ role: 'user', content: text }); proposals = []; box.value = ''; draw(); send.disabled = true; status.textContent = 'Thinking…';
      let r;
      try { r = await api('/v1/assistant', { method: 'POST', body: JSON.stringify({ messages: chat }) }); } finally { send.disabled = false; }
      if (!r.ok) { chat.pop(); status.textContent = ''; draw(); thread.append(h('div', { class: 'msg bad', role: 'alert', text: errText(r) + (r.status === 400 ? ' Use Start over to begin a new conversation.' : '') })); box.value = text; return; }
      chat.push({ role: 'assistant', content: r.body.text }); proposals = r.body.proposals || []; status.textContent = ''; draw(); say('Assistant replied');
    };
    send.addEventListener('click', ask);
    box.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); ask(); } });
    clear($('main')).append(
      h('div', { class: 'page-head' }, h('div', {}, h('h1', { text: 'Assistant' }), h('p', { class: 'sub', text: 'Describe what you need. The assistant drafts a request and checks it against the real policy, quota and capacity. It cannot submit or approve anything: you review the draft, submit it, and people approve it.' }))),
      h('section', { class: 'panel' }, h('div', { class: 'pad stack' }, thread, h('div', {}, h('label', { for: 'a-in', text: 'What do you need?' }), box, h('p', { class: 'help', text: 'Your questions and your team’s request names are sent to Anthropic’s API to answer. Ctrl or Cmd + Enter sends.' })),
        h('div', { class: 'actions' }, send, again), status)));
    draw();
    box.focus();
  }

  // ---------- new request ----------
  const templates = {
    kafka_topic: { type: 'kafka_topic', env: 'dev', name: '{t}.orders.events', partitions: 6, replication_factor: 3, min_isr: 2, retention_days: 7, cleanup_policy: 'delete', expected_mbps: 0.2 },
    es_index: { type: 'es_index', env: 'dev', name: '{t}-audit', shard_size_gb: 30, replicas: 1, ilm_policy: 'audit-90d', expected_storage_gb: 100, access_roles: ['{t}-*'] },
    redis_namespace: { type: 'redis_namespace', env: 'dev', name: '{t}:*', max_memory_gb: 2, eviction_policy: 'allkeys-lru', commands: ['+get', '+set'] },
    k8s_namespace: { type: 'k8s_namespace', env: 'dev', name: '{t}-app', cpu_cores: 2, memory_gb: 4, max_pods: 20 },
  };
  function viewNew() {
    const type = h('select', { id: 'n-type' }, Object.keys(templates).map((t) => h('option', { value: t, text: label(t) })));
    const area = h('textarea', { id: 'n-spec', spellcheck: 'false', 'aria-describedby': 'n-help' });
    const out = h('div', { 'aria-live': 'polite' });
    const path = h('section', { class: 'panel journey', 'aria-label': 'Journey' });
    const submit = h('button', { class: 'primary', text: 'Submit request', disabled: true });
    let planned = null;
    const idle = () => journey(path, 'What happens to this request', 'check the plan to see each step', planStages);
    const fill = () => {
      const tenant = me.tenant || 'tenant';
      const t = JSON.parse(JSON.stringify(templates[type.value]).replaceAll('{t}', tenant));
      area.value = JSON.stringify({ type: t.type, tenant, ...t }, null, 2);
      if (prefill) { area.value = prefill.text; type.value = prefill.type; prefill = null; }
      planned = null; submit.disabled = true; clear(out); idle();
    };
    const parse = () => { try { return JSON.parse(area.value); } catch (e) { clear(out).append(h('div', { class: 'msg bad', role: 'alert', text: 'That is not valid JSON: ' + e.message })); return null; } };
    const check = async (ev) => {
      const spec = parse(); if (!spec) return;
      const btn = ev.currentTarget; btn.disabled = true;
      try {
        const r = await api('/v1/plan', { method: 'POST', body: JSON.stringify(spec) });
        clear(out);
        if (!r.ok) { out.append(h('div', { class: 'msg bad', role: 'alert', text: errText(r) })); submit.disabled = true; return; }
        journey(path, 'What happens to this request', r.body.decision.allowed ? 'it can be submitted' : 'it stops at the first failed check', r.body.flow);
        renderPlan(r.body, out); planned = JSON.stringify(spec); submit.disabled = !r.body.decision.allowed; say(r.body.decision.allowed ? 'Plan passed' : 'Plan blocked');
      } finally { btn.disabled = false; }
    };
    area.addEventListener('input', () => { if (planned !== null && JSON.stringify((() => { try { return JSON.parse(area.value); } catch (_) { return null; } })()) !== planned) submit.disabled = true; });
    submit.addEventListener('click', async () => {
      const spec = parse(); if (!spec) return;
      if (JSON.stringify(spec) !== planned) { clear(out).append(h('div', { class: 'msg warn', text: 'The spec changed since the last check. Check the plan again first.' })); submit.disabled = true; return; }
      submit.disabled = true;
      const r = await api('/v1/requests', { method: 'POST', body: JSON.stringify(spec) });
      clear(out);
      if (!r.ok) { out.append(h('div', { class: 'msg bad', role: 'alert', text: errText(r) })); return; }
      out.append(h('div', { class: 'msg ok', role: 'alert' }, 'Submitted. ' + r.body.approvals_needed + ' human approval(s) needed. ', h('button', { text: 'View it', onclick: () => go('requests?id=' + encodeURIComponent(r.body.id)) })));
    });
    type.addEventListener('change', fill);
    clear($('main')).append(
      h('div', { class: 'page-head' }, h('div', {}, h('h1', { text: 'New request' }), h('p', { class: 'sub', text: 'Check the plan first. It shows policy, cost and capacity before anything is submitted. The server sets your tier.' }))),
      path, h('div', { class: 'split' },
        h('section', { class: 'panel' }, h('div', { class: 'pad stack' },
          h('div', {}, h('label', { for: 'n-type', text: 'Resource type' }), type),
          h('div', {}, h('label', { for: 'n-spec', text: 'Spec (JSON)' }), area, h('p', { id: 'n-help', class: 'help', text: 'Unknown fields are rejected. Editing the spec after a check disables Submit until you check again.' })),
          h('div', { class: 'actions' }, h('button', { text: 'Check plan', onclick: check }), submit))),
        h('aside', { 'aria-label': 'Plan result' }, h('section', { class: 'panel' }, h('div', { class: 'pad' }, out)))));
    fill();
    out.append(h('p', { class: 'sub', text: 'The plan appears here.' }));
  }

  function renderPlan(p, into) {
    const d = p.decision;
    into.append(h('div', { class: 'msg ' + (d.allowed ? 'ok' : 'bad'), role: 'alert', text: d.allowed ? 'Allowed by policy. ' + p.required_approvals + ' human approval(s) required.' : 'Blocked by policy.' }));
    for (const v of d.violations || []) into.append(h('div', { class: 'viol' }, h('b', { text: v.code }), h('div', { text: v.message }), h('div', { class: 'fix', text: 'Fix: ' + v.fix })));
    const stack = h('div', { class: 'stack' }); into.append(stack);
    if (p.monthly_cost_showback) stack.append(h('div', {}, h('div', { class: 'sub', text: 'Monthly showback, not billing' }), h('div', { class: 'figure', text: '$' + p.monthly_cost_showback.Total.toFixed(2) })));
    const c = p.capacity;
    if (c && c.capacity_gb > 0) {
      const fill = h('i'); fill.style.width = Math.min(c.utilization_after_pct, 100) + '%';
      stack.append(h('div', {}, h('div', { class: 'sub', text: label(c.resource) + ': ' + c.request_gb + ' GB requested' }), h('div', { class: 'figure', text: c.utilization_after_pct + '%' }), h('div', { class: 'help', text: 'of cluster capacity after this request' }),
        h('div', { class: 'meter' + (c.within_watermark ? '' : ' over'), role: 'img', 'aria-label': c.utilization_after_pct + ' percent utilisation after' }, fill)));
    }
    if (c && !c.within_quota) stack.append(h('p', { class: 'msg bad', text: 'Tenant quota of ' + c.tenant_quota_gb + ' GB would be exceeded.' }));
    for (const n of p.notes || []) stack.append(h('p', { class: 'help', text: 'Note: ' + n }));
  }


  // ---------- on the platforms: what was approved, set against what the reconciler found there ----------
  const liveState = {
    in_sync: ['ok', 'Matches', 'Found on the platform, and its settings match the approval.'],
    drifted: ['bad', 'Drifted', 'Found, but its live settings differ from the approval.'],
    unmanaged: ['bad', 'Not made by InfraPilot', 'A resource with this name was already there. InfraPilot will not change or delete it. To manage it, request adoption (people approve it, and nothing on the platform changes). Otherwise rename the request.'],
    missing: ['bad', 'Missing', 'Approved, but not on the platform, and the reconciler could not create it.'],
    unknown: ['wait', 'Could not check', 'The platform did not answer, so nothing is known about this one.'],
    not_checked: ['wait', 'Not checked yet', 'The reconciler has not looked at this one yet.'],
  };
  const typeName = { kafka_topic: 'Kafka topic', es_index: 'Elasticsearch index', redis_namespace: 'Redis namespace', k8s_namespace: 'Kubernetes namespace' };
  // Asks the assistant what to do first. It only recommends: the repair button below is the person's own
  // request, made as themselves, and people still approve it. The table above is complete without this.
  const actionWord = { repair: 'Repair', wait: 'Waiting for approval', investigate: 'Look into it', leave: 'Can wait' };
  function triagePanel() {
    const out = h('div', { 'aria-live': 'polite' });
    const ask = h('button', { class: 'secondary', text: 'Ask the assistant what to do first' });
    const draw = (v) => {
      const items = v.items || [];
      put(clear(out), v.note ? h('p', { class: 'sub', text: v.note }) : null,
        items.length ? h('ol', { class: 'plain triage' }, items.map((it) => h('li', {},
          h('div', { class: 'qrow' }, h('span', { class: 'mono', text: it.name }), h('span', { class: 'chip ' + (it.action === 'repair' ? 'bad' : 'wait'), text: actionWord[it.action] || it.action })),
          it.why ? h('p', { text: it.why }) : null,
          h('p', { class: 'sub', text: it.reason }),
          h('div', { class: 'actions' },
            it.action === 'repair' ? h('button', { class: 'primary', text: 'Request repair', onclick: async (e) => {
              e.target.disabled = true;
              const r = await api('/v1/requests/' + encodeURIComponent(it.request_id) + '/repair', { method: 'POST' });
              if (r.ok) go('requests?id=' + encodeURIComponent(r.body.id)); else { e.target.disabled = false; out.append(h('div', { class: 'msg warn', role: 'alert', text: errText(r) })); }
            } }) : null,
            h('button', { class: 'quiet', text: 'Open', onclick: () => go('requests?id=' + encodeURIComponent(it.request_id)) }))))) : null,
        h('p', { class: 'help', text: 'Written by the assistant from the facts in the table. It can only suggest: pressing Request repair opens a request that people must approve.' }));
    };
    ask.addEventListener('click', async () => {
      ask.disabled = true; put(clear(out), skeleton(2));
      const r = await api('/v1/assistant/triage', { method: 'POST' });
      ask.disabled = false;
      if (r.ok) draw(r.body); else put(clear(out), errorState(r, () => ask.click()));
    });
    return h('section', { class: 'card' }, h('h2', { text: 'What to do first' }), h('p', { class: 'sub', text: 'The assistant reads what has drifted or gone missing and suggests an order. It does not change anything.' }), ask, out);
  }

  async function viewLive() {
    const body = h('div');
    const triage = me.assistant ? triagePanel() : null; // built once, so a refresh does not wipe an answer
    const load = async () => {
      const r = await api('/v1/backend');
      if (!r.ok) { clear(body).append(errorState(r, load)); return; }
      const v = r.body, lines = v.resources || [], c = v.counts || {};
      const teams = new Set(lines.map((l) => l.tenant)).size > 1;
      const trouble = (c.drifted || 0) + (c.missing || 0) + (c.unmanaged || 0);
      const stat = (big, unit, text) => h('section', { class: 'card' }, h('div', { class: 'big' }, h('strong', { text: String(big) }), h('span', { text: unit })), h('p', { class: 'sub', text }));
      const row = (l) => {
        const [cls, word, why] = liveState[l.state] || ['', label(l.state), ''];
        return h('tr', {}, h('td', { class: 'mono', text: l.name }), teams ? h('td', { text: l.tenant }) : null, h('td', { text: typeName[l.type] || label(l.type) }),
          h('td', {}, h('span', { class: 'chip ' + cls, title: why, text: word })),
          h('td', { class: 'sub' }, (l.diffs || []).length ? h('ul', { class: 'plain' }, l.diffs.map((d) => h('li', { text: d }))) : (l.state === 'in_sync' ? '' : why)),
          h('td', {}, l.checked_at ? when(l.checked_at) : 'never'),
          h('td', {}, h('div', { class: 'actions' },
            l.state === 'unmanaged' ? confirmButton('Request adoption', '', async () => {
              const a = await api('/v1/requests/' + encodeURIComponent(l.request_id) + '/adopt', { method: 'POST' });
              if (a.ok) go('requests?id=' + encodeURIComponent(a.body.id)); else say(errText(a));
            }) : null,
            h('button', { class: 'quiet', text: l.state === 'drifted' ? 'Open to repair' : 'Open', onclick: () => go('requests?id=' + encodeURIComponent(l.request_id)) }))));
      };
      put(clear(body),
        v.stale && lines.length ? h('div', { class: 'msg warn', role: 'status', text: 'The reconciler has not reported for a while, so this may be out of date. Check that it is running (docs/OPERATIONS.md).' }) : null,
        h('div', { class: 'overview' },
          stat(c.in_sync || 0, 'match what was approved', 'Found on the platform with the approved settings.'),
          stat(trouble, 'need a person', trouble ? 'Drifted, missing or not made by InfraPilot. Open one to propose a repair or an adoption.' : 'Nothing has drifted or gone missing.')),
        triage && trouble ? triage : null,
        lines.length ? h('div', { class: 'tablewrap' }, h('table', {}, h('caption', { class: 'sr', text: 'Approved resources against the platform, worst first' }),
          h('thead', {}, h('tr', {}, ['Resource', teams ? 'Team' : null, 'Kind', 'On the platform', 'What differs', 'Checked', ''].filter((t) => t !== null).map((t) => h('th', { scope: 'col', text: t })))),
          h('tbody', {}, lines.map(row))))
          : emptyState('Nothing approved yet', 'Once a request is approved, it shows here with what the reconciler found on Kafka, Elasticsearch, Redis or Kubernetes.'),
        h('p', { class: 'sub', text: 'Looks only at resources someone approved. Anything created on the platform by hand, outside InfraPilot, is not listed.' }));
    };
    clear($('main')).append(h('div', { class: 'page-head' }, h('div', {}, h('h1', { text: 'On the platforms' }), h('p', { class: 'sub', text: 'What was approved, set against what the reconciler last found. Updates every 15 seconds.' })), h('button', { class: 'secondary', onclick: load, text: 'Refresh' })), body);
    body.append(skeleton(3));
    timer = setInterval(() => { if (!document.hidden) load().catch(() => {}); }, 15000);
    await load();
  }

  // ---------- operations (platform operators): queue and shared-pool health ----------
  async function viewOps() {
    const body = h('div');
    const load = async () => {
      const r = await api('/v1/ops');
      if (!r.ok) { clear(body).append(errorState(r, load)); return; }
      const o = r.body; o.pending = o.pending_requests; o.approved = o.approved_requests; const hours = o.oldest_pending_seconds / 3600;
      const age = o.pending ? (hours >= 1 ? hours.toFixed(1) + ' h' : Math.round(o.oldest_pending_seconds / 60) + ' min') : 'none';
      const stat = (big, unit, text) => h('section', { class: 'card' }, h('div', { class: 'big' }, h('strong', { text: big }), h('span', { text: unit })), h('p', { class: 'sub', text }));
      const pools = o.pools.length ? h('ul', { class: 'quotas' }, o.pools.map((p) => {
        const m = h('div', { class: 'meter ' + p.level, role: 'img', 'aria-label': p.utilization_pct + ' percent' }, h('i'));
        m.firstChild.style.width = Math.min(p.utilization_pct, 100) + '%';
        return h('li', {}, h('div', { class: 'qrow' }, h('span', { text: poolName[p.resource] || p.resource }),
          h('span', { class: 'num', text: p.used_gb + ' used + ' + p.reserved_gb + ' reserved of ' + p.capacity_gb + ' GB (' + p.utilization_pct + '%)' }),
          p.level !== 'ok' ? h('span', { class: 'chip ' + (p.level === 'warning' ? 'wait' : 'bad'), text: levelText[p.level] }) : null), m);
      })) : h('p', { class: 'sub', text: 'No pool capacity is configured, so capacity is not checked. Set capacity in the limits file.' });
      put(clear(body),
        o.illustrative_limits ? h('div', { class: 'msg warn', role: 'status', text: 'The pool sizes and tier limits are example numbers, not measurements, so capacity checks are only as good as these guesses. Replace them in the limits file (docs/LIMITS.md).' }) : null,
        h('div', { class: 'overview' },
          stat(String(o.pending), 'waiting for approval', o.pending ? 'Oldest has waited ' + age + '.' : 'Nothing is waiting.'),
          stat(String(o.approved), 'approved, open', 'Approved requests the reconciler keeps in place.'),
          stat(o.watermark_pct + '%', 'watermark', 'New requests are refused past this share of a pool.')),
        h('section', { class: 'card' }, h('h2', { text: 'Shared pools' }), h('p', { class: 'sub', text: 'Used plus what open requests hold, against capacity from the limits file.' }), pools),
        h('div', { class: 'actions' }, h('button', { text: 'Open monitoring', onclick: () => go('monitoring') }), h('span', { class: 'sub', text: ' Time series, 16 alerts and a Grafana dashboard come from scraping /metrics.' })));
    };
    clear($('main')).append(h('div', { class: 'page-head' }, h('div', {}, h('h1', { text: 'Operations' }), h('p', { class: 'sub', text: 'Queue and shared-pool health. Updates every 15 seconds.' })), h('button', { class: 'secondary', onclick: load, text: 'Refresh' })), body);
    body.append(skeleton(3));
    timer = setInterval(() => { if (!document.hidden) load().catch(() => {}); }, 15000);
    await load();
  }


  // ---------- monitoring: what is watched, and what it looks like ----------
  function viewMonitoring() {
    const repo = 'https://github.com/SukhmanAulakh18/infrapilot/blob/main/';
    const link = (text, path) => h('a', { class: 'btn', href: repo + path, target: '_blank', rel: 'noopener', text });
    const shot = (file, alt, cap) => h('figure', { class: 'shot' }, h('img', { src: file, alt, loading: 'lazy' }), h('figcaption', { class: 'sub', text: cap }));
    const watched = [
      ['Availability and speed', 'Burn-rate alerts on the error budget, p95 latency by route, and a down alert.'],
      ['Security', 'A failed audit hash chain pages someone. So does a stale token revocation list.'],
      ['Applying changes', 'Exactly one leader must be applying approved work. Stuck work reaches a dead-letter alert.'],
      ['Reality against approval', 'A live resource that differs from what was approved, or that InfraPilot did not create.'],
      ['Workflow and capacity', 'Requests waiting over four hours, and shared pools above 80 percent.']];
    clear($('main')).append(
      h('div', { class: 'page-head' }, h('div', {}, h('h1', { text: 'Monitoring' }), h('p', { class: 'sub', text: 'What is watched and what it looks like. The API and the reconciler each expose Prometheus metrics. Sixteen alert rules link to a runbook, and a Grafana dashboard ships with the project.' }))),
      h('section', { class: 'card' }, h('h2', { text: 'The Grafana dashboard' }), h('p', { class: 'sub', text: 'Request rate, error ratio, latency, the approval queue and how long the oldest request has waited, audit-chain health, pool use, reconciler leadership and drift.' }),
        shot('monitoring-grafana.jpg', 'The InfraPilot Grafana dashboard with request rate, error ratio, p95 latency, queue, audit chain, pool use and reconciler panels', 'Captured from the local Compose stack while a load tool ran against it. Not the hosted sandbox, which has no Prometheus.'),
        h('div', { class: 'actions' }, link('Dashboard definition', 'deploy/prometheus/grafana-dashboard.json'), link('Alert rules', 'deploy/prometheus/alerts.yml'), link('Runbook', 'docs/RUNBOOK.md'))),
      h('section', { class: 'card' }, h('h2', { text: 'Alerts' }), h('p', { class: 'sub', text: 'Every alert has a section in the runbook, and a test fails if one does not.' }),
        shot('monitoring-alerts.jpg', 'Prometheus showing the InfraPilot alert rules, with the drift alert firing', 'Prometheus on the same local stack. Drift is firing and an unmanaged resource is pending because resources were changed by hand during failure tests, which is what those alerts are for.')),
      h('section', { class: 'card' }, h('h2', { text: 'What is watched' }), h('ul', { class: 'watched' }, watched.map((w) => h('li', {}, h('strong', { text: w[0] }), h('span', { text: ' ' + w[1] }))))),
      h('section', { class: 'card' }, h('h2', { text: 'See it on your machine' }), h('p', { class: 'sub', text: 'Run the full stack with Prometheus, Alertmanager and Grafana beside it. Grafana opens on 127.0.0.1:3030 and the generated admin password is in deploy/compose/.env.' }), h('pre', {}, h('code', { text: 'MONITORING=1 deploy/compose/init.sh' })),
        h('p', { class: 'sub', text: 'On Kubernetes, deploy/k8s/observability has a PodMonitor, the same rules as a PrometheusRule, and the dashboard.' })));
  }

  // ---------- audit ----------
  async function viewAudit() {
    const { q } = route();
    const search = h('input', { id: 'a-q', type: 'search', 'data-search': '', placeholder: 'Actor, action or target', autocomplete: 'off' });
    const outc = h('select', { id: 'a-o', class: 'fixed' }, ['all', 'allow', 'deny'].map((s) => h('option', { value: s, text: s === 'all' ? 'All outcomes' : s })));
    search.value = q.get('q') || ''; outc.value = q.get('outcome') || 'all';
    const list = h('div'), ver = h('div', { 'aria-live': 'polite' }), cut = h('p', { class: 'sub', 'aria-live': 'polite' });
    let rows = null;
    const sync = () => { const p = new URLSearchParams(); if (outc.value !== 'all') p.set('outcome', outc.value); if (search.value.trim()) p.set('q', search.value.trim()); setQuery('audit', p); };
    const draw = () => {
      clear(list);
      if (rows === null) { list.append(skeleton(8)); return; }
      const n = search.value.trim().toLowerCase();
      const vis = rows.filter((e) => (outc.value === 'all' || e.outcome === outc.value) && (!n || [e.actor, e.action, e.target].join(' ').toLowerCase().includes(n)));
      if (!vis.length) { list.append(emptyState('No entries match', 'Change the search or outcome filter.')); return; }
      const shown = vis.slice(-300).reverse();
      put(list, h('div', { class: 'tablewrap' }, h('table', {}, h('caption', { class: 'sr', text: 'Audit log, newest first' }),
        h('thead', {}, h('tr', {}, ['No.', 'When', 'Actor', 'Action', 'Target', 'Outcome', 'Detail'].map((t) => h('th', { scope: 'col', text: t })))),
        h('tbody', {}, shown.map((e) => h('tr', {}, h('td', { class: 'num', text: e.id }), h('td', {}, when(e.ts)), h('td', { text: e.actor }), h('td', { text: e.action }), h('td', { class: 'mono', text: e.target }),
          h('td', {}, h('span', { class: 'chip ' + (e.outcome === 'allow' ? 'ok' : 'bad'), text: e.outcome })), h('td', { class: 'sub', text: e.detail || '' })))))),
        vis.length > 300 ? h('p', { class: 'help pad', text: 'Showing the newest 300 of ' + vis.length + ' matching entries.' }) : null);
    };
    const verify = async (ev) => {
      const b = ev.currentTarget; b.disabled = true; b.setAttribute('aria-busy', 'true'); clear(ver);
      try {
        const r = await api('/v1/audit/verify');
        if (!r.ok) { ver.append(h('div', { class: 'msg bad', role: 'alert', text: errText(r) })); return; }
        const v = r.body;
        ver.append(v.ok ? h('div', { class: 'msg ok', role: 'alert' }, 'Chain intact across ' + v.count + ' entries. Anchor this head hash outside the database:', h('span', { class: 'hash', text: v.head_hash }))
          : h('div', { class: 'msg bad', role: 'alert', text: 'Chain broken at entry ' + v.first_bad_index + '. ' + (v.reason || '') + ' Treat this as a security incident.' }));
      } finally { b.disabled = false; b.removeAttribute('aria-busy'); }
    };
    const load = async () => {
      rows = null; draw();
      const r = await api('/v1/audit');
      if (!r.ok) { clear(list).append(errorState(r, load)); return; }
      rows = r.body; cut.textContent = r.truncated ? 'Showing the newest ' + rows.length + ' audit entries. Older ones are in the database; Verify chain still checks all of them.' : ''; draw(); say(rows.length + ' audit entries');
    };
    search.addEventListener('input', () => { sync(); draw(); }); outc.addEventListener('change', () => { sync(); draw(); });
    clear($('main')).append(
      h('div', { class: 'page-head' }, h('div', {}, h('h1', { text: 'Audit log' }), h('p', { class: 'sub', text: 'Hash-chained and tamper-evident. Opening this page is itself audited.' })),
        h('div', { class: 'actions' }, h('button', { onclick: verify, text: 'Verify chain' }), h('button', { onclick: load, text: 'Reload' }))),
      h('div', { class: 'bar' }, h('div', { class: 'grow' }, h('label', { for: 'a-q', text: 'Search' }), search), h('div', {}, h('label', { for: 'a-o', text: 'Outcome' }), outc)),
      ver, cut, h('div', { class: 'panel' }, list));
    await load();
  }

  renderSignIn();
  (async () => { // a sandbox offers made-up people; anywhere else this is a 404 and nothing changes
    try { const r = await fetch('/demo/personas', { cache: 'no-store' }); if (r.ok) demo = await r.json(); } catch (_) { return; }
    if (demo && !token) renderSignIn();
  })();
})();
