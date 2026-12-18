'use strict';

/* ================= utilitaires ================= */
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const nf = new Intl.NumberFormat('fr-FR');
const nf1 = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 1 });
const nf2 = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 2 });
const SVGNS = 'http://www.w3.org/2000/svg';

function fmtBytes(b, digits = 1) {
  if (!b || b < 0) return '0 o';
  const u = ['o', 'Ko', 'Mo', 'Go', 'To'];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return `${b.toFixed(i === 0 ? 0 : digits).replace('.', ',')} ${u[i]}`;
}
const fmtRate = (b) => `${fmtBytes(b)}/s`;
const fmtPct = (p) => `${nf1.format(p ?? 0)} %`;
const fmtMs = (ms) => (ms < 1 ? '< 1 ms' : `${nf.format(ms)} ms`);
function fmtDuration(s) {
  s = Math.max(0, Math.floor(s));
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  if (d) return `${d} j ${h} h`;
  if (h) return `${h} h ${m} min`;
  if (m) return `${m} min`;
  return `${s} s`;
}
function fmtAgo(tsMs) {
  const s = Math.max(0, (Date.now() - tsMs) / 1000);
  if (s < 60) return 'à l’instant';
  return `il y a ${fmtDuration(s)}`;
}
const fmtHM = (tsSec) => new Date(tsSec * 1000).toLocaleTimeString('fr-FR', { hour: '2-digit', minute: '2-digit' });
const fmtHMS = (tsSec) => new Date(tsSec * 1000).toLocaleTimeString('fr-FR');
const fmtDateTime = (tsSec) => new Date(tsSec * 1000).toLocaleString('fr-FR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
const fmtLogTs = (ms) => {
  const d = new Date(ms);
  return `${d.toLocaleDateString('fr-FR', { day: '2-digit', month: '2-digit' })} ${d.toLocaleTimeString('fr-FR')}`;
};
const plural = (n, word, pl = `${word}s`) => `${nf.format(n)} ${n > 1 ? pl : word}`;
// % de la machine -> équivalent en cœurs (plus parlant sur un VPS 4 vCPU que « 3 % »).
const fmtCores = (pct, cores) => `${nf2.format((pct / 100) * cores)} cœur`;

function deltaHTML(cur, ref, suffix = '') {
  if (!ref) return '';
  const d = ((cur - ref) / ref) * 100;
  if (Math.abs(d) < 0.5) return `<span class="delta flat">= ${suffix}</span>`;
  return `<span class="delta ${d > 0 ? 'up' : 'down'}">${d > 0 ? '▲' : '▼'} ${nf.format(Math.round(Math.abs(d)))} %${suffix}</span>`;
}

// Couleur catégorielle attachée à l'entité (le site), jamais à son rang.
const seriesColor = (i) => (i < 8 ? `var(--series-${i + 1})` : 'var(--muted)');

async function api(path) {
  const r = await fetch(path, { cache: 'no-store' });
  let body = null;
  try { body = await r.json(); } catch { /* corps vide */ }
  if (!r.ok) throw new Error(body?.error || `HTTP ${r.status}`);
  return body;
}

function store(key, val) {
  try {
    if (val === undefined) return localStorage.getItem(key);
    localStorage.setItem(key, val);
  } catch { /* stockage indisponible */ }
  return null;
}

/* ================= tooltip ================= */
const tip = $('#tooltip');
function showTip(html, x, y) {
  tip.innerHTML = html;
  tip.hidden = false;
  const r = tip.getBoundingClientRect();
  let left = x + 14, top = y + 14;
  if (left + r.width > window.innerWidth - 8) left = x - r.width - 14;
  if (top + r.height > window.innerHeight - 8) top = y - r.height - 14;
  tip.style.left = `${Math.max(8, left)}px`;
  tip.style.top = `${Math.max(8, top)}px`;
}
const hideTip = () => { tip.hidden = true; };
const tipRow = (color, label, value) =>
  `<div class="t-row"><span>${color ? `<i style="background:${color}"></i>` : ''}${esc(label)}</span><b>${esc(value)}</b></div>`;
document.addEventListener('mouseover', (e) => {
  const t = e.target.closest('[data-tip]');
  if (t) showTip(t.dataset.tip, e.clientX, e.clientY);
});
document.addEventListener('mouseout', (e) => { if (e.target.closest('[data-tip]')) hideTip(); });

/* ================= graphiques SVG ================= */
function svgEl(tag, attrs = {}, parent) {
  const el = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  if (parent) parent.appendChild(el);
  return el;
}
// Pas de graduation « rond » (1, 2 ou 5 × 10^n) : les étiquettes tombent juste.
function niceStep(v) {
  if (!(v > 0)) return 1;
  const exp = Math.pow(10, Math.floor(Math.log10(v)));
  for (const m of [1, 2, 5, 10]) if (v <= m * exp) return m * exp;
  return 10 * exp;
}
// Maximum de l'axe = n pas ronds couvrant la valeur.
const niceMax = (v, n = 4) => niceStep(v / n) * n;
// Idem en unités binaires (1 Ko = 1024 o) pour les axes en octets.
function niceBytesMax(v, n = 4) {
  if (!(v > 0)) return 1024 * n;
  const k = Math.pow(1024, Math.floor(Math.log(v / n) / Math.log(1024)));
  return niceStep(v / n / k) * k * n;
}
// Étiquette d'axe en octets : décimale seulement si nécessaire.
function fmtBytesAxis(b) {
  if (!b) return '0';
  const u = ['o', 'Ko', 'Mo', 'Go', 'To'];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return `${nf1.format(Math.round(b * 10) / 10)} ${u[i]}`;
}
function legend(el, series) {
  el.innerHTML = series.length < 2 ? '' :
    series.map((s) => `<span><i style="background:${s.color}"></i>${esc(s.name)}</span>`).join('');
}

const redraws = new Map(); // id -> fonction de rendu (pour le resize)

/**
 * Courbes temporelles sur un seul axe Y. Les valeurs null coupent la courbe.
 * opts: { times: [sec], series: [{name, color, values}], yMax?, minYMax?, bytes?, fmtY, fmtTip, label }
 */
function lineChart(el, opts) {
  redraws.set(el.id, () => lineChart(el, opts));
  const { times, series } = opts;
  const W = el.clientWidth, H = el.clientHeight;
  const direct = series.length > 1 && series.length <= 4;
  const pad = { l: 56, r: direct ? 80 : 12, t: 10, b: 24 };
  el.innerHTML = '';
  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': opts.label || 'graphique' }, el);
  if (times.length < 2 || !series.length) {
    svgEl('text', { x: W / 2, y: H / 2, 'text-anchor': 'middle', class: 'empty' }, svg).textContent =
      series.length ? 'Collecte en cours…' : 'Aucune donnée';
    return;
  }
  const t0 = times[0], t1 = times[times.length - 1];
  const dataMax = Math.max(0, ...series.flatMap((s) => s.values.filter((v) => v != null)));
  const yMax = opts.yMax ?? (opts.bytes ? niceBytesMax(dataMax * 1.05) : niceMax(Math.max(dataMax * 1.05, opts.minYMax || 0)));
  const iw = W - pad.l - pad.r, ih = H - pad.t - pad.b;
  const x = (t) => pad.l + ((t - t0) / (t1 - t0 || 1)) * iw;
  const y = (v) => pad.t + ih - (Math.min(v, yMax) / yMax) * ih;
  const fmtT = t1 - t0 < 600 ? fmtHMS : fmtHM;

  for (let i = 0; i <= 4; i++) {
    const v = (yMax / 4) * i, yy = y(v);
    svgEl('line', { x1: pad.l, x2: W - pad.r, y1: yy, y2: yy, class: i === 0 ? 'baseline' : 'gridline' }, svg);
    svgEl('text', { x: pad.l - 8, y: yy + 4, 'text-anchor': 'end', class: 'tick' }, svg).textContent = opts.fmtY(v);
  }
  const nTicks = Math.max(2, Math.min(6, Math.floor(iw / 90)));
  for (let i = 0; i < nTicks; i++) {
    const t = t0 + ((t1 - t0) * i) / (nTicks - 1);
    const anchor = i === 0 ? 'start' : i === nTicks - 1 ? 'end' : 'middle';
    svgEl('text', { x: x(t), y: H - 6, 'text-anchor': anchor, class: 'tick' }, svg).textContent = fmtT(t);
  }

  const labels = [];
  for (const s of series) {
    let d = '', pen = false, last = null;
    s.values.forEach((v, i) => {
      if (v == null) { pen = false; return; }
      d += `${pen ? 'L' : 'M'}${x(times[i]).toFixed(1)},${y(v).toFixed(1)}`;
      pen = true;
      last = v;
    });
    svgEl('path', { d, fill: 'none', stroke: s.color, 'stroke-width': 2, 'stroke-linejoin': 'round', 'stroke-linecap': 'round' }, svg);
    if (direct && last != null) labels.push({ s, y: y(last) });
  }
  // Étiquettes directes en bout de courbe, écartées pour éviter les chevauchements.
  labels.sort((a, b) => a.y - b.y);
  for (let i = 1; i < labels.length; i++) labels[i].y = Math.max(labels[i].y, labels[i - 1].y + 13);
  for (const l of labels) {
    svgEl('text', { x: W - pad.r + 8, y: l.y + 4, class: 'tick', style: 'fill:var(--text-2)' }, svg).textContent = l.s.name;
  }

  const cross = svgEl('line', { y1: pad.t, y2: pad.t + ih, class: 'crosshair', visibility: 'hidden' }, svg);
  const dots = series.map((s) => svgEl('circle', { r: 4, fill: s.color, stroke: 'var(--surface)', 'stroke-width': 2, visibility: 'hidden' }, svg));
  const hit = svgEl('rect', { x: pad.l, y: pad.t, width: iw, height: ih, fill: 'transparent' }, svg);
  hit.addEventListener('mousemove', (ev) => {
    const rect = svg.getBoundingClientRect();
    const px = ((ev.clientX - rect.left) / rect.width) * W;
    const t = t0 + ((px - pad.l) / iw) * (t1 - t0);
    let lo = 0, hi = times.length - 1;
    while (hi - lo > 1) { const mid = (lo + hi) >> 1; if (times[mid] < t) lo = mid; else hi = mid; }
    const i = Math.abs(times[lo] - t) < Math.abs(times[hi] - t) ? lo : hi;
    const xx = x(times[i]);
    cross.setAttribute('x1', xx); cross.setAttribute('x2', xx); cross.setAttribute('visibility', 'visible');
    series.forEach((s, k) => {
      const v = s.values[i];
      dots[k].setAttribute('visibility', v == null ? 'hidden' : 'visible');
      if (v != null) { dots[k].setAttribute('cx', xx); dots[k].setAttribute('cy', y(v)); }
    });
    const rows = series.map((s) => tipRow(s.color, s.name, s.values[i] == null ? '—' : (opts.fmtTip || opts.fmtY)(s.values[i]))).join('');
    showTip(`<div class="t-title">${fmtHMS(times[i])}</div>${rows}`, ev.clientX, ev.clientY);
  });
  hit.addEventListener('mouseleave', () => {
    cross.setAttribute('visibility', 'hidden');
    dots.forEach((d) => d.setAttribute('visibility', 'hidden'));
    hideTip();
  });
}

function roundedTopBar(x, y, w, h, r) {
  r = Math.min(r, w / 2, h);
  return `M${x},${y + h}V${y + r}Q${x},${y} ${x + r},${y}H${x + w - r}Q${x + w},${y} ${x + w},${y + r}V${y + h}Z`;
}

/** Histogramme vertical, une seule série. opts: { items: [{label, value, tip}], color, fmtY, label } */
function barChart(el, opts) {
  redraws.set(el.id, () => barChart(el, opts));
  const { items } = opts;
  const W = el.clientWidth, H = el.clientHeight;
  const pad = { l: 44, r: 4, t: 8, b: 22 };
  el.innerHTML = '';
  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': opts.label || 'histogramme' }, el);
  if (!items.length) {
    svgEl('text', { x: W / 2, y: H / 2, 'text-anchor': 'middle', class: 'empty' }, svg).textContent = 'Aucune donnée';
    return;
  }
  const yMax = niceMax(Math.max(3, ...items.map((d) => d.value)), 3);
  const iw = W - pad.l - pad.r, ih = H - pad.t - pad.b;
  const slot = iw / items.length, gap = 2, bw = Math.max(1, slot - gap);
  for (let i = 0; i <= 3; i++) {
    const v = (yMax / 3) * i, yy = pad.t + ih - (v / yMax) * ih;
    svgEl('line', { x1: pad.l, x2: W - pad.r, y1: yy, y2: yy, class: i === 0 ? 'baseline' : 'gridline' }, svg);
    svgEl('text', { x: pad.l - 8, y: yy + 4, 'text-anchor': 'end', class: 'tick' }, svg).textContent = opts.fmtY(v);
  }
  const every = Math.ceil(items.length / Math.max(2, Math.floor(iw / 48)));
  const bars = [];
  items.forEach((d, i) => {
    const bx = pad.l + i * slot + gap / 2;
    const h = (d.value / yMax) * ih;
    bars.push(h > 0 ? svgEl('path', { d: roundedTopBar(bx, pad.t + ih - h, bw, h, 4), fill: d.color || opts.color, class: 'bar' }, svg) : null);
    if (i % every === 0) {
      svgEl('text', { x: bx + bw / 2, y: H - 6, 'text-anchor': 'middle', class: 'tick' }, svg).textContent = d.label;
    }
    const hit = svgEl('rect', { x: pad.l + i * slot, y: pad.t, width: slot, height: ih, fill: 'transparent' }, svg);
    hit.addEventListener('mousemove', (ev) => {
      bars.forEach((b, k) => b && b.classList.toggle('dim', k !== i));
      showTip(d.tip, ev.clientX, ev.clientY);
    });
    hit.addEventListener('mouseleave', () => { bars.forEach((b) => b && b.classList.remove('dim')); hideTip(); });
  });
}

function hbars(items, fmt = (v) => nf.format(v), empty = 'Aucune donnée') {
  if (!items?.length) return `<p class="muted small">${esc(empty)}</p>`;
  const max = Math.max(...items.map((d) => d.value)) || 1;
  const total = items.reduce((a, d) => a + d.value, 0);
  return `<div class="hbars">${items.map((d) => `
    <div class="hbar" title="${esc(d.name)}">
      <span class="name">${esc(d.name)}</span><span class="val">${esc(fmt(d.value))}${items.length > 1 && total ? ` <span class="muted">· ${Math.round((d.value / total) * 100)} %</span>` : ''}</span>
      <span class="track"><span style="width:${((d.value / max) * 100).toFixed(1)}%"></span></span>
    </div>`).join('')}</div>`;
}

const meterHTML = (pct, label) =>
  `<div class="meter ${meterCls(pct)}" role="meter" aria-label="${esc(label)}" aria-valuenow="${Math.round(pct)}" aria-valuemin="0" aria-valuemax="100"><span style="width:${Math.min(100, Math.max(0, pct)).toFixed(1)}%"></span></div>`;

let resizeTimer;
window.addEventListener('resize', () => {
  clearTimeout(resizeTimer);
  resizeTimer = setTimeout(() => redraws.forEach((fn, id) => { if (document.getElementById(id)?.offsetParent) fn(); }), 150);
});

/* ================= statuts ================= */
function siteState(s) {
  if (s.kind === 'worker') return s.running ? { cls: 'good', label: 'Actif' } : { cls: 'critical', label: 'Arrêté' };
  if (!s.listening) return { cls: 'critical', label: 'Arrêté' };
  if (!s.health.checkedAt) return { cls: 'muted', label: 'Vérification…' };
  if (s.health.ok) return { cls: 'good', label: 'En ligne' };
  return { cls: 'critical', label: s.health.status ? `Health ${s.health.status}` : 'Health KO' };
}
function unitState(u) {
  if (u.active === 'active') return { cls: 'good', label: u.sub === 'exited' ? 'actif (oneshot)' : 'actif' };
  if (u.active === 'failed') return { cls: 'critical', label: 'en échec' };
  if (u.active === 'absent') return { cls: 'muted', label: 'non installé' };
  return { cls: 'warning', label: u.active || 'inconnu' };
}
const LEVEL = { critical: { cls: 'critical', label: 'Critique' }, warning: { cls: 'warning', label: 'Attention' }, info: { cls: 'muted', label: 'Info' } };
const statusHTML = (st) => `<span class="status ${st.cls}">${esc(st.label)}</span>`;
const meterCls = (p) => (p >= 90 ? 'crit' : p >= 75 ? 'warn' : '');

/* ================= état + navigation ================= */
const TABS = ['overview', 'sites', 'visitors', 'logs', 'connections'];
const state = { tab: 'overview', overview: null, visitors: null, visitorsAt: 0, siteColors: new Map(), procSort: 'cpu' };
let pendingLogSource = null;

function setLive(ok, err) {
  $('#live-dot').className = `live-dot ${ok ? 'ok' : 'err'}`;
  const b = $('#global-error');
  b.hidden = ok;
  if (!ok) b.textContent = `Impossible de joindre l’API : ${err}`;
}
const showErr = (e) => setLive(false, e.message);

function selectTab(tab) {
  state.tab = tab;
  $$('.tabs button').forEach((b) => b.setAttribute('aria-selected', String(b.dataset.tab === tab)));
  $$('.tab-panel').forEach((p) => { p.hidden = p.id !== `tab-${tab}`; });
  if (location.hash !== `#${tab}`) history.replaceState(null, '', `#${tab}`);
  if (tab !== 'logs') stopStream();
  hideTip();
  return refresh(true);
}

// Cible d'une alerte / d'un lien : "site:slug", "unit:nom", "tab:onglet".
async function goTarget(target) {
  const [kind, id] = target.split(/:(.*)/s);
  if (kind === 'site') {
    await selectTab('sites');
    const card = document.getElementById(`site-${id}`);
    if (card) { card.scrollIntoView({ behavior: 'smooth', block: 'center' }); card.classList.remove('flash'); void card.offsetWidth; card.classList.add('flash'); }
  } else if (kind === 'unit') {
    pendingLogSource = `unit:${id}`;
    await selectTab('logs');
  } else if (kind === 'tab') {
    await selectTab(id);
    if (id === 'overview') $('#alerts-card')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }
}

$$('.tabs button').forEach((b) => b.addEventListener('click', () => selectTab(b.dataset.tab)));
document.addEventListener('click', (e) => {
  const g = e.target.closest('[data-goto]');
  if (g) { goTarget(`tab:${g.dataset.goto}`); return; }
  const t = e.target.closest('[data-target]');
  if (t) { goTarget(t.dataset.target); return; }
  const l = e.target.closest('[data-logs]');
  if (l) { pendingLogSource = l.dataset.logs; selectTab('logs'); return; }
  const p = e.target.closest('[data-procsort]');
  if (p) {
    state.procSort = p.dataset.procsort;
    $$('[data-procsort]').forEach((b) => b.setAttribute('aria-pressed', String(b === p)));
    if (state.overview) renderProcs(state.overview);
  }
});

/* ================= données partagées ================= */
async function loadOverview() {
  const o = await api('/api/overview?history=1');
  for (const k of ['history', 'sites', 'alerts', 'units', 'disks', 'topCpu', 'topMem']) o[k] ||= [];
  for (const s of o.sites) { s.domains ||= []; s.healthHistory ||= []; }
  o.net.ifaces ||= [];
  state.overview = o;
  o.sites.forEach((s) => { if (!state.siteColors.has(s.slug)) state.siteColors.set(s.slug, seriesColor(state.siteColors.size)); });
  const h = o.host;
  $('#host-name').textContent = h.hostname || 'VPS';
  $('#host-sub').textContent = `${h.os || 'Linux'} · noyau ${h.kernel} · en ligne depuis ${fmtDuration(h.uptimeSeconds)}`;
  document.title = `${h.hostname} · VPS Monitor`;
  renderAlertBadge(o.alerts);
  return o;
}

// Les stats Cloudflare servent aussi aux cartes des sites et aux KPI : cache 60 s côté client.
async function loadVisitorsData(force = false) {
  if (!force && state.visitors && Date.now() - state.visitorsAt < 60000) return state.visitors;
  state.visitors = await api('/api/visitors');
  state.visitorsAt = Date.now();
  return state.visitors;
}

function hostStatsFor(site) {
  const v = state.visitors;
  if (!v?.hosts) return null;
  const hs = v.hosts.filter((h) => site.domains.includes(h.host));
  if (!hs.length) return null;
  const req = hs.reduce((a, h) => a + h.requests, 0);
  return {
    visits: hs.reduce((a, h) => a + h.visits, 0), requests: req,
    err5xx: req ? hs.reduce((a, h) => a + h.err5xxPct * h.requests, 0) / req : 0,
  };
}

function dailySummary(v) {
  const d = v?.daily || [];
  if (d.length < 2) return null;
  const today = d[d.length - 1], yesterday = d[d.length - 2];
  const prev = d.slice(Math.max(0, d.length - 9), d.length - 2);
  const avg = prev.length ? prev.reduce((a, x) => a + x.uniques, 0) / prev.length : 0;
  return { today, yesterday, avg7: avg };
}

/* ================= alertes ================= */
function renderAlertBadge(alerts) {
  const b = $('#alert-badge');
  const crit = alerts.filter((a) => a.level === 'critical').length;
  const warn = alerts.filter((a) => a.level === 'warning').length;
  b.hidden = !crit && !warn;
  b.innerHTML = [crit && statusHTML({ cls: 'critical', label: `${crit}` }), warn && statusHTML({ cls: 'warning', label: `${warn}` })].filter(Boolean).join('');
  b.title = `${plural(crit, 'alerte critique', 'alertes critiques')}, ${plural(warn, 'avertissement')}`;
}

function renderAlerts(alerts) {
  $('#alerts-meta').textContent = alerts.length ? `${plural(alerts.length, 'alerte')} · recalculées toutes les ${state.overview.sampleInterval} s` : '';
  $('#alerts').innerHTML = alerts.length ? `<div class="alert-list">${alerts.map((a) => `
    <div class="alert-row">
      ${statusHTML(LEVEL[a.level] || LEVEL.info)}
      <div style="min-width:0"><div class="a-title">${esc(a.title)}</div><div class="a-detail">${esc(a.detail)}</div></div>
      <div class="a-side">depuis ${esc(fmtHM(a.since))}${a.target && a.target !== 'tab:overview' ? `<br><button class="link" data-target="${esc(a.target)}">${a.target.startsWith('unit:') ? 'Logs' : 'Voir'} →</button>` : ''}</div>
    </div>`).join('')}</div>`
    : `<div class="all-good">${statusHTML({ cls: 'good', label: 'Aucune alerte' })}<span class="small">Sites, disque, mémoire, CPU, pression et services dans les seuils.</span></div>`;
}

/* ================= vue d'ensemble ================= */
function tileHTML(t) {
  return `<div class="tile${t.target ? ' clickable' : ''}"${t.target ? ` data-target="${esc(t.target)}"` : ''}>
    <div class="label">${esc(t.label)}</div>
    <div class="value">${t.html ?? esc(t.value)}${t.unit ? `<small>${esc(t.unit)}</small>` : ''}</div>
    ${t.meter ?? (t.pct !== undefined ? meterHTML(t.pct, t.label) : '')}
    <div class="sub">${t.subHTML ?? esc(t.sub ?? '')}</div>
  </div>`;
}

function renderHero(o) {
  const crit = o.alerts.filter((a) => a.level === 'critical').length;
  const warn = o.alerts.filter((a) => a.level === 'warning').length;
  const web = o.sites.filter((s) => s.kind === 'site'), workers = o.sites.filter((s) => s.kind === 'worker');
  const up = web.filter((s) => s.listening && s.health.ok);
  const down = [...web.filter((s) => !(s.listening && s.health.ok)), ...workers.filter((w) => !w.running)];
  const measured = web.filter((s) => s.availability >= 0);
  const avail = measured.length ? measured.reduce((a, s) => a + s.availability, 0) / measured.length : null;
  const p95 = Math.max(0, ...o.sites.map((s) => s.latP95 || 0));
  const conns = o.sites.reduce((a, s) => a + s.connections, 0);
  const v = state.visitors;
  const visits = v?.hosts?.reduce((a, h) => a + h.visits, 0);
  const ds = dailySummary(v);

  $('#hero').innerHTML = [
    {
      label: 'État global', target: 'tab:overview',
      html: crit ? statusHTML({ cls: 'critical', label: plural(crit, 'critique') }) : warn ? statusHTML({ cls: 'warning', label: plural(warn, 'avertissement') }) : statusHTML({ cls: 'good', label: 'Tout va bien' }),
      sub: crit || warn ? o.alerts[0].title : `${plural(web.length, 'site')} · ${plural(workers.length, 'worker')} · ${plural(o.units.length, 'service')} surveillés`,
    },
    {
      label: 'Sites en ligne', value: `${up.length}`, unit: `/ ${web.length}`, target: 'tab:sites',
      sub: down.length ? `hors ligne : ${down.map((s) => s.slug).join(', ')}` : `tous répondent${workers.length ? ` · ${workers.filter((w) => w.running).length}/${workers.length} workers actifs` : ''}`,
    },
    {
      label: 'Disponibilité · 1 h', value: avail == null ? '—' : fmtPct(avail), target: 'tab:sites',
      sub: measured.length > 1 ? (() => { const w = measured.reduce((a, s) => (s.availability < a.availability ? s : a)); return `moyenne · pire : ${w.slug} ${fmtPct(w.availability)}`; })() : p95 ? `latence p95 ${fmtMs(p95)}` : 'health check',
    },
    v?.configured ? {
      label: `Visites · 24 h${v.demo ? ' (démo)' : ''}`, value: visits != null ? nf.format(visits) : '—', target: 'tab:visitors',
      subHTML: ds ? `${nf.format(ds.yesterday.uniques)} visiteurs uniques hier${deltaHTML(ds.yesterday.uniques, ds.avg7, ' vs moy. 7 j')}` : 'Cloudflare Analytics',
    } : { label: 'Visites · 24 h', value: '—', target: 'tab:visitors', sub: 'Cloudflare non configuré' },
    {
      label: 'Connexions actives', value: nf.format(conns), target: 'tab:connections',
      sub: `vers les sites · SSH ${o.tcp.ssh} · TCP établies ${o.tcp.established}`,
    },
  ].map(tileHTML).join('');
}

function renderTiles(o) {
  const h = o.host, m = o.mem, c = o.cpu;
  const appsPct = m.total ? (m.used / m.total) * 100 : 0;
  const cachePct = m.total ? (Math.min(m.cache, m.total - m.used) / m.total) * 100 : 0;
  const disk = o.disks[0];
  const loadPct = (h.load[0] / h.cores) * 100;
  const tiles = [
    {
      label: 'CPU', value: fmtPct(c.total), pct: c.total,
      sub: `user ${nf1.format(c.user)} · sys ${nf1.format(c.system)} · iowait ${nf1.format(c.iowait)} · steal ${nf1.format(c.steal)}`,
    },
    {
      label: 'Mémoire', value: fmtBytes(m.used), unit: `/ ${fmtBytes(m.total)}`,
      meter: `<div class="meter stack ${meterCls(appsPct)}" role="meter" aria-label="Mémoire" aria-valuenow="${Math.round(appsPct)}" aria-valuemin="0" aria-valuemax="100">
        <span style="width:${appsPct.toFixed(1)}%"></span><span class="seg-cache" style="width:${cachePct.toFixed(1)}%"></span></div>`,
      subHTML: `<span class="mini-legend" style="margin:0"><span><i style="background:var(--series-1)"></i>applis ${fmtPct(appsPct)}</span><span><i style="background:var(--seq-250)"></i>cache ${fmtBytes(m.cache, 0)}</span>${m.swapTotal ? `<span>swap ${fmtBytes(m.swapUsed)}</span>` : ''}</span>`,
    },
    ...o.disks.map((d) => ({
      label: `Disque ${d.path}`, value: fmtPct(d.pct), pct: d.pct,
      sub: `${fmtBytes(d.avail)} libres / ${fmtBytes(d.size, 0)}${d.inodesTotal ? ` · inodes ${fmtPct((100 * d.inodesUsed) / d.inodesTotal)}` : ''}`,
    })),
    {
      label: 'I/O disque', value: fmtRate(o.diskIO.readBps + o.diskIO.writeBps), pct: o.diskIO.util,
      sub: `lecture ${fmtRate(o.diskIO.readBps)} · écriture ${fmtRate(o.diskIO.writeBps)} · occupé ${fmtPct(o.diskIO.util)}`,
    },
    { label: 'Réseau', value: `↓ ${fmtRate(o.net.rxBps)}`, sub: `↑ ${fmtRate(o.net.txBps)} · hors loopback` },
    {
      label: 'Charge', value: nf2.format(h.load[0]), unit: `/ ${h.cores} cœurs`, pct: loadPct,
      sub: `5 min ${nf2.format(h.load[1])} · 15 min ${nf2.format(h.load[2])} · ${h.runningThreads} en cours`,
    },
    {
      label: 'Pression CPU · 60 s', value: fmtPct(o.psi.cpu.avg60), pct: o.psi.cpu.avg60,
      sub: `mémoire ${fmtPct(o.psi.memory.avg60)} · I/O ${fmtPct(o.psi.io.avg60)}`,
    },
    { label: 'Processus', value: nf.format(h.procs), sub: `${nf.format(h.threads)} threads · ${nf.format(h.fdOpen)} fichiers ouverts · uptime ${fmtDuration(h.uptimeSeconds)}` },
  ];
  $('#tiles').innerHTML = tiles.map(tileHTML).join('');
}

function renderOverviewCharts(o) {
  const hs = o.history, times = hs.map((p) => p.t);
  const sys = [
    { name: 'CPU', color: 'var(--series-1)', values: hs.map((p) => p.cpu) },
    { name: 'Mémoire', color: 'var(--series-2)', values: hs.map((p) => p.mem) },
    { name: 'iowait', color: 'var(--series-3)', values: hs.map((p) => p.iowait) },
    { name: 'Steal', color: 'var(--series-4)', values: hs.map((p) => p.steal) },
  ];
  legend($('#legend-sys'), sys);
  lineChart($('#chart-sys'), { times, series: sys, yMax: 100, fmtY: (v) => `${Math.round(v)} %`, fmtTip: fmtPct, label: 'CPU et mémoire' });

  const net = [
    { name: 'Entrant', color: 'var(--series-1)', values: hs.map((p) => p.rxBps) },
    { name: 'Sortant', color: 'var(--series-2)', values: hs.map((p) => p.txBps) },
  ];
  legend($('#legend-net'), net);
  lineChart($('#chart-net'), { times, series: net, bytes: true, fmtY: fmtBytesAxis, fmtTip: fmtRate, label: 'Trafic réseau' });

  const io = [
    { name: 'Lecture', color: 'var(--series-1)', values: hs.map((p) => p.readBps) },
    { name: 'Écriture', color: 'var(--series-2)', values: hs.map((p) => p.writeBps) },
  ];
  legend($('#legend-io'), io);
  lineChart($('#chart-io'), { times, series: io, bytes: true, fmtY: fmtBytesAxis, fmtTip: fmtRate, label: 'I/O disque' });

  const psi = [
    { name: 'CPU', color: 'var(--series-1)', values: hs.map((p) => p.psiCpu) },
    { name: 'Mémoire', color: 'var(--series-2)', values: hs.map((p) => p.psiMem) },
    { name: 'I/O', color: 'var(--series-3)', values: hs.map((p) => p.psiIo) },
  ];
  legend($('#legend-psi'), psi);
  lineChart($('#chart-psi'), { times, series: psi, minYMax: 4, fmtY: (v) => `${nf1.format(v)} %`, fmtTip: fmtPct, label: 'Pression' });
}

function renderSitesMini(o) {
  $('#sites-mini').innerHTML = o.sitesError && !o.sites.length
    ? `<p class="muted small">${esc(o.sitesError)}</p>`
    : o.sites.length ? `<div class="rows">${o.sites.map((s) => `
      <div class="row">
        <span class="swatch" style="background:${state.siteColors.get(s.slug)}"></span>
        <span class="grow"><button class="link" style="color:inherit;font-size:inherit" data-target="site:${esc(s.slug)}"><b>${esc(s.slug)}</b></button> <span class="muted small">${esc(s.domains[0] || (s.port ? `:${s.port}` : s.unit))}</span></span>
        ${s.kind === 'worker' ? `<span class="muted small">worker · ${fmtBytes(s.memBytes, 0)} · ${plural(s.pids, 'processus', 'processus')}</span>` : `<span class="muted small num">${s.availability >= 0 ? fmtPct(s.availability) : ''}</span>
        <span class="muted small num">${s.connections} conn.</span>
        <span class="muted small num">${s.health.status ? fmtMs(s.health.latencyMs) : ''}</span>`}
        ${statusHTML(siteState(s))}
      </div>`).join('')}</div>` : '<p class="muted small">Aucun site détecté.</p>';
}

// "Mon 2026-09-28 21:53:06 CEST" -> ms epoch (heure locale du VPS), 0 si illisible.
function parseSystemdTs(s) {
  const m = /(\d{4})-(\d{2})-(\d{2}) (\d{2}):(\d{2}):(\d{2})/.exec(s || '');
  return m ? new Date(+m[1], m[2] - 1, +m[3], +m[4], +m[5], +m[6]).getTime() : 0;
}

function renderServices(o) {
  $('#services').innerHTML = o.units?.length ? `<div class="rows">${o.units.map((u) => `
    <div class="row">
      <span class="grow"><span class="mono">${esc(u.name)}</span>${u.active === 'active' && parseSystemdTs(u.since) ? ` <span class="muted small">depuis ${esc(fmtDuration((Date.now() - parseSystemdTs(u.since)) / 1000))}</span>` : ''}</span>
      ${u.restarts ? `<span class="muted small">${plural(u.restarts, 'redémarrage')}</span>` : ''}
      ${u.found ? `<button class="link" data-logs="unit:${esc(u.name)}">logs</button>` : ''}
      ${statusHTML(unitState(u))}
    </div>`).join('')}</div>` : '<p class="muted small">Chargement…</p>';
}

function renderProcs(o) {
  const list = state.procSort === 'cpu' ? o.topCpu : o.topMem;
  const cores = o.host.cores;
  $('#procs').innerHTML = `<div class="table-wrap"><table><thead><tr>
    <th>Processus</th><th>Utilisateur</th><th class="num">CPU</th><th class="num">Mémoire</th><th class="num">Threads</th><th>Démarré</th></tr></thead><tbody>
    ${(list || []).map((p) => `<tr>
      <td><span class="proc-name">${esc(p.name)}</span> <span class="muted small">#${p.pid}</span>
        <span class="sub">${p.site ? `site <b>${esc(p.site)}</b> · ` : ''}${esc(p.unit || '—')}</span></td>
      <td>${esc(p.user)}</td>
      <td class="num">${fmtPct(p.cpuPct)}<span class="sub">${fmtCores(p.cpuPct, cores)}</span></td>
      <td class="num">${fmtBytes(p.rss)}<span class="sub">${fmtPct((100 * p.rss) / o.mem.total)}</span></td>
      <td class="num">${p.threads}</td>
      <td>${esc(fmtAgo(p.startedAt * 1000))}</td>
    </tr>`).join('')}</tbody></table></div>
    <p class="muted small" style="margin-top:8px">CPU en % de la machine entière (${cores} cœurs), mesuré sur ${o.sampleInterval} s. Seul le nom du binaire est affiché, jamais la ligne de commande (elle peut contenir des secrets).</p>`;
}

function renderSysInfo(o) {
  const h = o.host;
  const kv = [
    ['Hôte', h.hostname],
    ['Système', `${h.os} (${h.arch})`],
    ['Noyau', h.kernel],
    ['Processeur', `${h.cpuModel || '—'} · ${h.cores} cœurs`],
    ['Démarrage', `${fmtDateTime(h.bootTime)} (${fmtDuration(h.uptimeSeconds)})`],
    ['Redémarrage requis', h.rebootRequired ? `oui${h.rebootPkgs?.length ? ` — ${h.rebootPkgs.join(', ')}` : ''}` : 'non'],
    ['Threads', `${nf.format(h.runningThreads)} en cours / ${nf.format(h.threads)}`],
    ['Fichiers ouverts', `${nf.format(h.fdOpen)} / ${nf.format(h.fdMax)}`],
    ['Swap', o.mem.swapTotal ? `${fmtBytes(o.mem.swapUsed)} / ${fmtBytes(o.mem.swapTotal)}` : 'aucun'],
    ['Disques physiques', `${o.diskIO.disks}`],
    ['Échantillonnage', `toutes les ${o.sampleInterval} s · historique 1 h en mémoire`],
  ];
  $('#sysinfo').innerHTML = `<dl class="kv">${kv.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(v)}</dd>`).join('')}</dl>`;
  const ifs = (o.net.ifaces || []).filter((i) => i.rxTotal + i.txTotal > 0);
  $('#ifaces').innerHTML = ifs.length ? `<div class="table-wrap"><table><thead><tr><th>Interface</th><th class="num">↓ /s</th><th class="num">↑ /s</th><th class="num">Reçu</th><th class="num">Envoyé</th></tr></thead><tbody>
    ${ifs.map((i) => `<tr><td class="mono">${esc(i.name)}</td><td class="num">${fmtRate(i.rxBps)}</td><td class="num">${fmtRate(i.txBps)}</td><td class="num">${fmtBytes(i.rxTotal)}</td><td class="num">${fmtBytes(i.txTotal)}</td></tr>`).join('')}
    </tbody></table></div>` : '<p class="muted small">Aucune interface active.</p>';
}

function renderOverview(o) {
  renderHero(o);
  renderAlerts(o.alerts);
  renderTiles(o);
  renderOverviewCharts(o);
  renderSitesMini(o);
  renderServices(o);
  renderProcs(o);
  renderSysInfo(o);
}

/* ================= sites ================= */
// 60 segments d'une minute sur la dernière heure, à partir des health checks.
function uptimeBarHTML(s) {
  const hist = s.healthHistory || [];
  const now = Math.floor(Date.now() / 1000), start = now - 3600;
  const buckets = Array.from({ length: 60 }, () => ({ ok: 0, ko: 0 }));
  for (const h of hist) {
    const i = Math.floor((h.t - start) / 60);
    if (i >= 0 && i < 60) buckets[i][h.ok ? 'ok' : 'ko']++;
  }
  const segs = buckets.map((b, i) => {
    const t = start + i * 60;
    const cls = !b.ok && !b.ko ? '' : !b.ko ? 'ok' : !b.ok ? 'down' : 'partial';
    const label = !b.ok && !b.ko ? 'aucune mesure' : `${b.ok} OK · ${b.ko} en échec`;
    return `<span class="${cls}" data-tip="${esc(`<div class="t-title">${fmtHM(t)} – ${fmtHM(t + 60)}</div>${esc(label)}`)}"></span>`;
  }).join('');
  return `<div class="uptime">
    <div class="uptime-head"><span>Disponibilité · 1 h</span><b>${s.availability >= 0 ? fmtPct(s.availability) : '—'}</b></div>
    <div class="uptime-bar" role="img" aria-label="Disponibilité minute par minute sur la dernière heure">${segs}</div>
    <div class="uptime-foot"><span>il y a 1 h</span><span>${s.failures ? `${plural(s.failures, 'échec')} · dernier à ${fmtHM(s.lastIncident)}` : `${plural(s.checks, 'contrôle')}, aucun échec`}</span><span>maintenant</span></div>
  </div>`;
}

function renderSitesKpis(o) {
  const web = o.sites.filter((s) => s.kind === 'site'), workers = o.sites.filter((s) => s.kind === 'worker');
  const up = web.filter((s) => s.listening && s.health.ok).length;
  const measured = web.filter((s) => s.availability >= 0);
  const avail = measured.length ? measured.reduce((a, s) => a + s.availability, 0) / measured.length : null;
  const mem = o.sites.reduce((a, s) => a + s.memBytes, 0);
  const cpu = o.sites.reduce((a, s) => a + s.cpuPct, 0);
  const restarts = o.sites.reduce((a, s) => a + s.restarts1h, 0);
  const oom = o.sites.reduce((a, s) => a + s.oomKills, 0);
  const p95 = Math.max(0, ...o.sites.map((s) => s.latP95 || 0));
  const v = state.visitors;
  $('#sites-kpis').innerHTML = [
    { label: 'Sites en ligne', value: `${up}`, unit: `/ ${web.length}`, sub: 'écoute + /api/health en 2xx/3xx' },
    workers.length ? { label: 'Workers actifs', value: `${workers.filter((w) => w.running).length}`, unit: `/ ${workers.length}`, sub: 'services sans port (Quadlet)' } : null,
    { label: 'Disponibilité moyenne · 1 h', value: avail == null ? '—' : fmtPct(avail), sub: `health check toutes les ${o.sampleInterval * 3} s` },
    { label: 'Latence p95 (pire site)', value: o.sites.some((s) => s.checks) ? fmtMs(p95) : '—', sub: 'depuis le VPS, hors réseau Cloudflare' },
    { label: 'RAM (sites + workers)', value: fmtBytes(mem), sub: `${fmtPct((100 * mem) / o.mem.total)} de la machine · CPU ${fmtPct(cpu)}` },
    { label: 'Redémarrages · 1 h', value: nf.format(restarts), sub: `OOM kills : ${oom}` },
    v?.configured ? { label: `Visites · 24 h${v.demo ? ' (démo)' : ''}`, value: nf.format(v.hosts?.reduce((a, h) => a + h.visits, 0) || 0), sub: 'tous domaines, Cloudflare' } : null,
  ].filter(Boolean).map(tileHTML).join('');
}

function renderSites(o) {
  const err = $('#sites-error');
  err.hidden = !o.sitesError;
  if (o.sitesError) err.innerHTML = `Lecture de la config cloudflared impossible : <code>${esc(o.sitesError)}</code>. Déclare les sites avec <code>SITES=slug:port:domaine</code>.`;
  renderSitesKpis(o);
  const cores = o.host.cores;

  $('#site-cards').innerHTML = o.sites.map((s) => {
    const memPct = s.memLimit ? (s.memBytes / s.memLimit) * 100 : null;
    const cf = hostStatsFor(s);
    const stat = (k, v, sub) => `<div><div class="k">${esc(k)}</div><div class="v">${v}</div><div class="sub">${sub}</div></div>`;
    return `
    <article class="card site-card" id="site-${esc(s.slug)}">
      <div class="site-head">
        <div style="min-width:0">
          <h2><span class="swatch" style="background:${state.siteColors.get(s.slug)}"></span>${esc(s.slug)}</h2>
          <div class="domains">${s.kind === 'worker' ? `<span class="mono">${esc(s.unit)}</span>` : ''}${s.domains.map((d) => `<a href="https://${esc(d)}" target="_blank" rel="noopener noreferrer">${esc(d)}</a>`).join(' · ') || (s.kind === 'worker' ? '' : 'aucun domaine')}</div>
        </div>
        ${statusHTML(siteState(s))}
      </div>
      <div class="site-stats">
        ${s.kind === 'worker' ? stat('Processus', nf.format(s.pids), 'dans le service') : stat('Connexions', nf.format(s.connections), 'actives')}
        ${stat('CPU', s.cgroupFound ? fmtPct(s.cpuPct) : '—', s.cgroupFound ? fmtCores(s.cpuPct, cores) : s.listening ? 'cgroup introuvable' : 'service arrêté')}
        ${stat('RAM', s.cgroupFound ? fmtBytes(s.memBytes, 0) : '—', memPct !== null ? `${fmtPct(memPct)} de ${fmtBytes(s.memLimit, 0)}` : s.memPeak ? `pic ${fmtBytes(s.memPeak, 0)}` : 'pas de limite')}
        ${s.kind === 'worker' ? `${stat('Pic RAM', s.memPeak ? fmtBytes(s.memPeak, 0) : '—', 'depuis le démarrage')}${stat('Pression', s.cgroupFound ? fmtPct(Math.max(s.psi.cpu.avg60, s.psi.memory.avg60, s.psi.io.avg60)) : '—', 'max CPU/mém/IO · 60 s')}`
          : `${stat('Latence p50', s.checks && s.availability > 0 ? fmtMs(s.latP50) : '—', s.checks && s.availability > 0 ? `p95 ${fmtMs(s.latP95)}` : 'health check')}${stat('Visites · 24 h', cf ? nf.format(cf.visits) : '—', cf ? `5xx ${fmtPct(cf.err5xx)}` : state.visitors?.configured ? 'aucun trafic' : 'Cloudflare non configuré')}`}
        ${stat('Redémarrages', nf.format(s.restarts1h), `1 h · OOM ${s.oomKills}`)}
      </div>
      ${memPct !== null ? meterHTML(memPct, 'RAM / limite') : ''}
      ${s.kind === 'worker' ? '<p class="muted small" style="margin-top:12px">Worker : service Quadlet sans port ni domaine, surveillé par ses processus (pas de health check HTTP).</p>' : uptimeBarHTML(s)}
      <div class="site-foot">
        ${s.startedAt ? `<span title="${esc(fmtDateTime(s.startedAt))}">démarré ${esc(fmtAgo(s.startedAt * 1000))}</span>` : ''}
        ${s.cgroupFound ? `<span>${plural(s.pids, 'processus', 'processus')}</span>` : ''}
        ${s.memPeak ? `<span>pic RAM ${fmtBytes(s.memPeak, 0)}</span>` : ''}
        ${s.cgroupFound ? `<span title="% du temps où le conteneur attendait la ressource (60 s)">PSI cpu ${nf1.format(s.psi.cpu.avg60)} · mém ${nf1.format(s.psi.memory.avg60)} · io ${nf1.format(s.psi.io.avg60)}</span>` : ''}
        ${s.port ? `<span>:${s.port}</span>` : ''}${s.kind === 'site' && s.unit !== `${s.slug}.service` ? `<span class="mono">${esc(s.unit)}</span>` : ''}
        ${s.user ? `<span>${esc(s.user)}</span>` : ''}
        ${s.health.error ? `<span title="${esc(s.health.error)}">${s.listening ? 'health injoignable' : 'rien n’écoute sur ce port'}</span>` : ''}
        ${s.uid >= 0 ? `<button class="link" data-logs="site:${esc(s.slug)}">Logs →</button><button class="link" data-export="/api/logs/export?source=site:${encodeURIComponent(s.slug)}&amp;range=24h&amp;format=txt">Logs 24 h ↓</button>` : ''}
      </div>
    </article>`;
  }).join('') || '<p class="muted">Aucun site détecté.</p>';

  const hs = o.history, times = hs.map((p) => p.t);
  const perSite = (fn, list = o.sites) => list.map((s) => ({ name: s.slug, color: state.siteColors.get(s.slug), values: hs.map((p) => (p.sites?.[s.slug] ? fn(p.sites[s.slug]) : null)) }));

  const conns = perSite((x) => x.c, o.sites.filter((s) => s.kind === 'site'));
  legend($('#legend-conns'), conns);
  lineChart($('#chart-conns'), { times, series: conns, minYMax: 4, fmtY: (v) => nf1.format(v), label: 'Connexions actives par site' });

  const running = (fn) => perSite(fn).filter((_, i) => o.sites[i].cgroupFound);
  const cpu = running((x) => x.cpu);
  legend($('#legend-scpu'), cpu);
  lineChart($('#chart-scpu'), { times, series: cpu, minYMax: 1, fmtY: (v) => `${nf1.format(v)} %`, fmtTip: fmtPct, label: 'CPU par site' });

  const mem = running((x) => x.mem);
  legend($('#legend-smem'), mem);
  lineChart($('#chart-smem'), { times, series: mem, bytes: true, fmtY: fmtBytesAxis, fmtTip: (v) => fmtBytes(v), label: 'Mémoire par site' });

  // Latence : les health checks de tous les sites partent au même instant -> axe commun.
  const ltimes = [...new Set(o.sites.flatMap((s) => (s.healthHistory || []).map((h) => h.t)))].sort((a, b) => a - b);
  const lat = o.sites.filter((s) => s.healthHistory?.length).map((s) => {
    const byT = new Map(s.healthHistory.map((h) => [h.t, h.ok ? h.lat : null]));
    return { name: s.slug, color: state.siteColors.get(s.slug), values: ltimes.map((t) => byT.get(t) ?? null) };
  });
  legend($('#legend-lat'), lat);
  lineChart($('#chart-lat'), { times: ltimes, series: lat, minYMax: 4, fmtY: (v) => `${nf1.format(v)} ms`, label: 'Latence du health check' });
}

/* ================= visiteurs ================= */
const PANELS = [
  ['countries', 'Pays'], ['paths', 'Pages'], ['referers', 'Référents'],
  ['devices', 'Appareils'], ['browsers', 'Navigateurs'], ['statuses', 'Codes HTTP'],
];
const DEVICE = { desktop: 'Ordinateur', mobile: 'Mobile', tablet: 'Tablette' };

async function loadVisitors() {
  const v = await loadVisitorsData(true);
  const body = $('#visitors-body');
  if (!v.configured) {
    body.innerHTML = `<div class="banner banner-info">
      <b>Statistiques de visite non configurées.</b> Le trafic passe par Cloudflare Tunnel sans reverse proxy local :
      les visiteurs viennent donc de l’API Analytics de Cloudflare.
      <ol>
        <li>Cloudflare → My Profile → API Tokens → <i>Create Custom Token</i>, permission <code>Zone · Analytics · Read</code> sur la zone.</li>
        <li>Renseigne <code>CF_API_TOKEN</code> et <code>CF_ZONE_ID</code> (page Overview de la zone) dans <code>/etc/vps-monitor/config.env</code>.</li>
        <li><code>sudo systemctl restart vps-monitor</code></li>
      </ol>
      Pour tester l’interface sans token : <code>CF_DEMO=true</code>.</div>`;
    return;
  }
  const hosts = v.hosts || [];
  const sum = (f) => hosts.reduce((a, h) => a + f(h), 0);
  const visits = sum((h) => h.visits), reqs = sum((h) => h.requests), bytes = sum((h) => h.bytes);
  const w = (f) => (reqs ? sum((h) => f(h) * h.requests) / reqs : 0);
  const ds = dailySummary(v);
  const errs = [v.error && `Analytics 24 h : ${v.error}`, v.dailyError && `Historique 30 j : ${v.dailyError}`,
    ...Object.entries(v.panelErrors || {}).map(([k, e]) => `Panneau « ${PANELS.find((p) => p[0] === k)?.[1] || k} » : ${e}`)].filter(Boolean);

  body.innerHTML = `
    ${v.demo ? '<div class="banner banner-warning"><b>Données de démonstration</b> (CF_DEMO=true) : chiffres fictifs pour tester l’interface.</div>' : ''}
    ${errs.length ? `<div class="banner banner-warning">${errs.map(esc).join('<br>')}</div>` : ''}
    <div class="tiles hero">
      ${tileHTML({ label: 'Visites · 24 h', value: nf.format(visits), sub: `${plural(hosts.length, 'domaine')} · ${nf1.format(visits ? reqs / visits : 0)} requêtes / visite` })}
      ${tileHTML({ label: 'Visiteurs uniques · hier', value: ds ? nf.format(ds.yesterday.uniques) : '—', subHTML: ds ? `${deltaHTML(ds.yesterday.uniques, ds.avg7, ' vs moy. 7 j')} · aujourd’hui (en cours) ${nf.format(ds.today.uniques)}` : 'zone entière' })}
      ${tileHTML({ label: 'Pages vues · hier', value: ds ? nf.format(ds.yesterday.pageViews) : '—', subHTML: ds ? `${nf1.format(ds.yesterday.uniques ? ds.yesterday.pageViews / ds.yesterday.uniques : 0)} pages / visiteur` : '' })}
      ${tileHTML({ label: 'Erreurs 5xx · 24 h', html: `${esc(fmtPct(w((h) => h.err5xxPct)))}`, sub: `4xx ${fmtPct(w((h) => h.err4xxPct))} · vues par les visiteurs` })}
    </div>
    <div class="tiles">
      ${tileHTML({ label: 'Requêtes · 24 h', value: nf.format(reqs), sub: 'trafic « eyeball »' })}
      ${tileHTML({ label: 'Bande passante · 24 h', value: fmtBytes(bytes), sub: `${fmtBytes(visits ? bytes / visits : 0)} / visite` })}
      ${tileHTML({ label: 'Servi depuis le cache', value: fmtPct(w((h) => h.cachedPct)), pct: w((h) => h.cachedPct), sub: 'SSR Next = surtout « dynamic »' })}
      ${tileHTML({ label: 'Menaces · hier', value: ds ? nf.format(ds.yesterday.threats) : '—', sub: 'bloquées à l’edge (WAF, Bot Fight)' })}
      ${tileHTML({ label: 'Visiteurs uniques · 30 j', value: v.daily?.length ? nf.format(v.daily.reduce((a, d) => a + d.uniques, 0)) : '—', sub: 'somme des uniques journaliers' })}
    </div>
    <article class="card">
      <header class="card-head"><h2>Visiteurs uniques par jour</h2><span class="muted small">30 derniers jours · zone entière · jour UTC</span></header>
      <div class="chart short" id="chart-daily"></div>
    </article>
    ${hosts.length > 1 ? `<article class="card">
      <header class="card-head"><h2>Comparatif par domaine</h2><span class="muted small">24 h</span></header>
      <div class="table-wrap"><table><thead><tr><th>Domaine</th><th class="num">Visites</th><th class="num">Requêtes</th><th class="num">Données</th><th class="num">4xx</th><th class="num">5xx</th><th class="num">Cache</th><th>Pic</th></tr></thead><tbody>
      ${hosts.map((h) => `<tr><td>${esc(h.host)}</td><td class="num">${nf.format(h.visits)}</td><td class="num">${nf.format(h.requests)}</td><td class="num">${fmtBytes(h.bytes)}</td>
        <td class="num">${fmtPct(h.err4xxPct)}</td><td class="num">${fmtPct(h.err5xxPct)}</td><td class="num">${fmtPct(h.cachedPct)}</td><td>${fmtHM(h.peakHour)}</td></tr>`).join('')}
      </tbody></table></div></article>` : ''}
    <div class="host-grid">${hosts.map((h, i) => `
      <article class="card">
        <header class="card-head"><h2>${esc(h.host)}</h2><span class="muted small">visites par heure · 24 h</span></header>
        <div class="host-kpis">
          <div><div class="v">${nf.format(h.visits)}</div><div class="k">visites</div></div>
          <div><div class="v">${nf.format(h.requests)}</div><div class="k">requêtes</div></div>
          <div><div class="v">${fmtBytes(h.bytes)}</div><div class="k">données</div></div>
          <div><div class="v">${fmtPct(h.err5xxPct)}</div><div class="k">erreurs 5xx</div></div>
          <div><div class="v">${fmtHM(h.peakHour)}</div><div class="k">heure de pointe</div></div>
        </div>
        <div class="chart short" id="chart-host-${i}"></div>
        <div class="six">${PANELS.map(([key, title]) => `<div><h3>${title}</h3>${v.panelErrors?.[key] ? '<p class="panel-err">indisponible</p>'
          : hbars((h.breakdowns?.[key] || []).map((c) => ({ name: key === 'devices' ? DEVICE[c.name] || c.name : c.name, value: c.requests })))}</div>`).join('')}</div>
      </article>`).join('') || '<p class="muted">Aucun trafic sur les dernières 24 h.</p>'}
    </div>
    <p class="muted small">Source : Cloudflare GraphQL Analytics (trafic « eyeball », hors requêtes internes). Répartitions en nombre de requêtes. Mis à jour ${fmtAgo(v.updatedAt * 1000)} · cache 5 min.</p>`;

  barChart($('#chart-daily'), {
    color: 'var(--series-1)', fmtY: (x) => nf.format(Math.round(x)), label: 'Visiteurs uniques par jour',
    items: (v.daily || []).map((d) => ({
      label: `${d.date.slice(8, 10)}/${d.date.slice(5, 7)}`, value: d.uniques,
      tip: `<div class="t-title">${esc(new Date(`${d.date}T12:00:00Z`).toLocaleDateString('fr-FR', { weekday: 'long', day: 'numeric', month: 'long' }))}</div>
        ${tipRow('', 'Visiteurs uniques', nf.format(d.uniques))}${tipRow('', 'Pages vues', nf.format(d.pageViews))}${tipRow('', 'Requêtes', nf.format(d.requests))}${tipRow('', 'Menaces', nf.format(d.threats))}`,
    })),
  });
  hosts.forEach((h, i) => barChart($(`#chart-host-${i}`), {
    color: 'var(--series-1)', fmtY: (x) => nf.format(Math.round(x)), label: `Visites par heure sur ${h.host}`,
    items: h.hourly.map((p) => ({
      label: `${fmtHM(p.t).slice(0, 2)}h`, value: p.visits,
      tip: `<div class="t-title">${fmtHM(p.t)} – ${fmtHM(p.t + 3600)}</div>${tipRow('', 'Visites', nf.format(p.visits))}${tipRow('', 'Requêtes', nf.format(p.requests))}`,
    })),
  }));
}

/* ================= logs ================= */
const logState = { entries: [], es: null, max: 200 };
const PRIO = (p) => (p <= 3 ? ['err', 'ERR'] : p === 4 ? ['warn', 'WARN'] : p === 7 ? ['info', 'DBG'] : ['info', 'INFO']);

function logLineHTML(e, fresh) {
  const [cls, lbl] = PRIO(e.priority);
  return `<div class="log-line${cls === 'err' ? ' p-err' : ''}${fresh ? ' fresh' : ''}">
    <span class="ts">${esc(fmtLogTs(e.t))}</span><span class="lvl ${cls}">${lbl}</span>
    <span class="src" title="${esc(e.unit || '')}">${esc(e.ident || e.unit || '')}</span><span class="msg">${esc(e.message)}</span></div>`;
}
function matchesFilter(e) {
  const f = $('#log-filter').value.trim().toLowerCase();
  return !f || e.message.toLowerCase().includes(f) || (e.ident || '').toLowerCase().includes(f);
}
function renderLogKpis() {
  const es = logState.entries;
  const err = es.filter((e) => e.priority <= 3).length, warn = es.filter((e) => e.priority === 4).length;
  const idents = new Set(es.map((e) => e.ident || e.unit)).size;
  const span = es.length > 1 ? (es[0].t - es[es.length - 1].t) / 1000 : 0;
  $('#log-kpis').innerHTML = [
    { label: 'Lignes chargées', value: nf.format(es.length), sub: span ? `sur ${fmtDuration(span)}` : '' },
    { label: 'Erreurs', html: err ? statusHTML({ cls: 'critical', label: nf.format(err) }) : '0', sub: 'priorité ≤ 3' },
    { label: 'Avertissements', html: warn ? statusHTML({ cls: 'warning', label: nf.format(warn) }) : '0', sub: 'priorité 4' },
    { label: 'Sources', value: nf.format(idents), sub: 'programmes distincts' },
    (() => { const perMin = span ? (es.length / span) * 60 : 0; return perMin >= 1 || !span
      ? { label: 'Débit', value: span ? nf1.format(perMin) : '—', unit: '/ min', sub: 'lignes par minute' }
      : { label: 'Débit', value: nf1.format(perMin * 60), unit: '/ h', sub: 'lignes par heure' }; })(),
  ].map(tileHTML).join('');
}
function renderLogs() {
  const shown = logState.entries.filter(matchesFilter);
  $('#log-table').innerHTML = shown.map((e) => logLineHTML(e)).join('') || '<p class="muted small" style="padding:14px">Aucune ligne.</p>';
  $('#log-meta').textContent = `${plural(shown.length, 'ligne')} · plus récentes en haut${logState.es ? ' · flux en direct actif' : ''}`;
  renderLogKpis();
}

async function loadLogSources() {
  if ($('#log-source').options.length) return;
  const sources = await api('/api/log-sources');
  const groups = {};
  sources.forEach((s) => (groups[s.group] ||= []).push(s));
  $('#log-source').innerHTML = Object.entries(groups).map(([g, list]) =>
    `<optgroup label="${esc(g)}">${list.map((s) => `<option value="${esc(s.id)}">${esc(s.label)}</option>`).join('')}</optgroup>`).join('');
  const saved = store('vpsmon.logsource');
  if (saved && sources.some((s) => s.id === saved)) $('#log-source').value = saved;
}

function logQuery() {
  const p = new URLSearchParams({ source: $('#log-source').value });
  if ($('#log-priority').value) p.set('priority', $('#log-priority').value);
  return p;
}

async function loadLogs() {
  await loadLogSources();
  if (pendingLogSource) {
    if ([...$('#log-source').options].some((o) => o.value === pendingLogSource)) $('#log-source').value = pendingLogSource;
    pendingLogSource = null;
  }
  store('vpsmon.logsource', $('#log-source').value);
  logState.max = Number($('#log-count').value);
  const q = logQuery();
  q.set('n', logState.max);
  $('#log-meta').textContent = 'Chargement…';
  const entries = await api(`/api/logs?${q}`);
  logState.entries = entries.reverse();
  renderLogs();
  if ($('#log-live').checked) startStream();
}

function stopStream() {
  if (logState.es) { logState.es.close(); logState.es = null; }
}
function startStream() {
  stopStream();
  const es = new EventSource(`/api/logs/stream?${logQuery()}`);
  logState.es = es;
  es.onmessage = (ev) => {
    const e = JSON.parse(ev.data);
    logState.entries.unshift(e);
    if (logState.entries.length > logState.max) logState.entries.length = logState.max;
    renderLogKpis();
    if (!matchesFilter(e)) return;
    const table = $('#log-table');
    if (!table.querySelector('.log-line')) table.innerHTML = '';
    table.insertAdjacentHTML('afterbegin', logLineHTML(e, true));
    while (table.children.length > logState.max) table.lastElementChild.remove();
  };
  es.onerror = () => { $('#log-meta').textContent = 'Flux interrompu, reconnexion…'; };
  renderLogs();
}

['#log-source', '#log-priority', '#log-count'].forEach((s) => $(s).addEventListener('change', () => loadLogs().catch(showErr)));
$('#log-refresh').addEventListener('click', () => loadLogs().catch(showErr));
$('#log-filter').addEventListener('input', renderLogs);
$('#log-live').addEventListener('change', (e) => { if (e.target.checked) startStream(); else { stopStream(); renderLogs(); } });

/* ================= exports ================= */
let toastTimer;
function toast(html, level = '') {
  const t = $('#toast');
  t.className = `toast ${level}`;
  t.innerHTML = html;
  t.hidden = false;
  clearTimeout(toastTimer);
  if (level !== 'busy') toastTimer = setTimeout(() => { t.hidden = true; }, level === 'error' ? 9000 : 5000);
}

// Téléchargement via fetch : une erreur (400, 429…) s'affiche au lieu de produire un fichier d'erreur.
async function download(url) {
  toast('Préparation de l’export…', 'busy');
  const t0 = Date.now();
  try {
    const r = await fetch(url, { cache: 'no-store' });
    if (!r.ok) {
      let msg = `HTTP ${r.status}`;
      try { msg = (await r.json()).error || msg; } catch { /* corps non JSON */ }
      throw new Error(msg);
    }
    const blob = await r.blob();
    const name = (/filename="([^"]+)"/.exec(r.headers.get('Content-Disposition') || '') || [])[1] || 'export';
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 10000);
    toast(`${statusHTML({ cls: 'good', label: 'Exporté' })} <span class="mono">${esc(name)}</span> · ${fmtBytes(blob.size)} · ${nf1.format((Date.now() - t0) / 1000)} s`);
  } catch (e) {
    toast(`${statusHTML({ cls: 'critical', label: 'Échec de l’export' })} ${esc(e.message)}`, 'error');
  }
}

function logExportURL() {
  const p = logQuery();
  const f = $('#log-filter').value.trim();
  if (f) p.set('grep', f);
  p.set('format', $('#exp-format').value);
  if ($('#exp-range').value === 'custom') {
    if ($('#exp-since').value) p.set('since', $('#exp-since').value);
    if ($('#exp-until').value) p.set('until', $('#exp-until').value);
  } else {
    p.set('range', $('#exp-range').value);
  }
  return `/api/logs/export?${p}`;
}

$('#exp-range').addEventListener('change', (e) => {
  const custom = e.target.value === 'custom';
  $('#exp-custom').hidden = !custom;
  if (custom && !$('#exp-since').value) {
    // Pré-remplit « hier même heure → maintenant », en heure locale.
    const iso = (d) => new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
    $('#exp-until').value = iso(new Date());
    $('#exp-since').value = iso(new Date(Date.now() - 86400000));
  }
});
$('#exp-go').addEventListener('click', async () => {
  $('#exp-go').disabled = true;
  try { await loadLogSources(); await download(logExportURL()); } finally { $('#exp-go').disabled = false; }
});
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-export]');
  if (b) download(b.dataset.export);
});

/* ================= connexions ================= */
async function loadConnections() {
  const { summary: s, tailscale: ts, logins } = await api('/api/connections');
  const KNOWN = { 22: 'SSH', 53: 'DNS', 80: 'HTTP', 443: 'HTTPS', 631: 'CUPS', 5353: 'mDNS', 9100: 'vps-monitor', 41641: 'Tailscale' };
  const peers = ts.peers || [];
  const online = peers.filter((p) => p.online && !p.self).length;
  const sshCount = s.sshSessions.reduce((a, x) => a + x.count, 0);
  const siteConns = (state.overview?.sites || []).reduce((a, x) => a + x.connections, 0);
  $('#conn-tiles').innerHTML = [
    { label: 'TCP établies', value: nf.format(s.established), sub: `dont ${siteConns} vers les sites` },
    { label: 'Ports en écoute', value: nf.format(s.listeners.length), sub: `${s.listeners.filter((l) => !['127.0.0.1', '::1'].includes(l.addr) && !l.addr.startsWith('127.')).length} hors loopback` },
    { label: 'TIME_WAIT', value: nf.format(s.states.TIME_WAIT || 0), sub: 'connexions en fermeture' },
    { label: 'Connexions SSH', value: nf.format(sshCount), sub: plural(logins.length, 'session ouverte', 'sessions ouvertes') },
    { label: 'Tailnet', value: `${online}`, unit: `/ ${Math.max(0, peers.length - 1)}`, sub: 'autres appareils en ligne' },
    { label: 'Sortantes', value: nf.format(s.outbound.reduce((a, x) => a + x.count, 0)), sub: `${plural(s.outbound.length, 'destination')} (top 10)` },
  ].map(tileHTML).join('');

  $('#conn-inbound').innerHTML = hbars(s.inbound.map((p) => ({ name: `${p.label || KNOWN[p.port] || 'port'} · :${p.port}`, value: p.count })), undefined, 'Aucune connexion entrante.');
  $('#conn-outbound').innerHTML = hbars(s.outbound.map((p) => ({ name: p.ip, value: p.count })), undefined, 'Aucune connexion sortante.');

  $('#conn-ssh').innerHTML = `
    <h3 class="muted small" style="margin-bottom:6px">Sessions ouvertes (who)</h3>
    ${logins.length ? `<div class="table-wrap"><table><thead><tr><th>Utilisateur</th><th>TTY</th><th>Depuis</th><th>Origine</th></tr></thead><tbody>
      ${logins.map((l) => `<tr><td>${esc(l.user)}</td><td class="mono">${esc(l.tty)}</td><td>${esc(l.since)}</td><td class="mono">${esc(l.from || '—')}</td></tr>`).join('')}
    </tbody></table></div>` : '<p class="muted small">Aucune session interactive.</p>'}
    <h3 class="muted small" style="margin:14px 0 6px">Pairs TCP sur le port SSH</h3>
    ${hbars(s.sshSessions.map((x) => ({ name: x.ip, value: x.count })), undefined, 'Aucune connexion SSH.')}`;

  $('#conn-tailscale').innerHTML = ts.error ? `<p class="muted small">${esc(ts.error)}</p>` : `
    <div class="table-wrap"><table><thead><tr><th>Appareil</th><th>IP tailnet</th><th>OS</th><th>Propriétaire</th><th>État</th></tr></thead><tbody>
    ${peers.map((p) => `<tr>
      <td><b>${esc(p.name)}</b>${p.self ? ' <span class="tag">cette machine</span>' : ''}<div class="muted small">${esc(p.dnsName)}</div></td>
      <td class="mono">${esc((p.ips || [])[0] || '')}</td>
      <td>${esc(p.os)}</td>
      <td>${(p.tags || []).map((t) => `<span class="tag">${esc(t)}</span>`).join('') || esc(p.user)}</td>
      <td>${p.online ? statusHTML({ cls: 'good', label: 'en ligne' })
        : statusHTML({ cls: 'muted', label: p.lastSeen && !p.lastSeen.startsWith('0001') ? `vu ${fmtAgo(Date.parse(p.lastSeen))}` : 'hors ligne' })}</td>
    </tr>`).join('')}</tbody></table></div>`;

  const siteByPort = new Map((state.overview?.sites || []).map((x) => [x.port, x.slug]));
  $('#conn-listeners').innerHTML = `<div class="table-wrap"><table><thead><tr><th>Adresse</th><th class="num">Port</th><th>Utilisateur</th><th>Rôle</th></tr></thead><tbody>
    ${s.listeners.map((l) => {
      const role = siteByPort.get(l.port) ? `site ${siteByPort.get(l.port)}` : s.inbound.find((p) => p.port === l.port)?.label || KNOWN[l.port] || '';
      return `<tr><td class="mono">${esc(l.addr)}</td><td class="num">${l.port}</td><td>${esc(l.user || '—')}</td><td>${esc(role)}</td></tr>`;
    }).join('')}</tbody></table></div>`;
}

/* ================= boucle de rafraîchissement ================= */
let lastConns = 0;
async function refresh(force = false) {
  const now = Date.now();
  try {
    if (state.tab === 'overview' || state.tab === 'sites') {
      // Les stats Cloudflare alimentent les KPI : chargées en tâche de fond, sans bloquer.
      loadVisitorsData().then(() => { if (state.overview && state.tab === 'sites') renderSitesKpis(state.overview); }).catch(() => {});
      const o = await loadOverview();
      if (state.tab === 'overview') renderOverview(o); else renderSites(o);
    } else if (state.tab === 'visitors') {
      if (force || now - state.visitorsAt > 60000) await loadVisitors();
    } else if (state.tab === 'connections') {
      if (force || now - lastConns > 10000) {
        lastConns = now;
        if (!state.overview) await loadOverview();
        await loadConnections();
      }
    } else if (state.tab === 'logs' && force) {
      await loadLogs();
    }
    setLive(true);
  } catch (e) {
    showErr(e);
  }
}

api('/api/me').then((me) => { $('#me').textContent = me.login || me.name || ''; }).catch(() => {});
loadOverview().catch(() => {});
const initialTab = location.hash.slice(1);
selectTab(TABS.includes(initialTab) ? initialTab : 'overview');
window.addEventListener('hashchange', () => {
  const tab = location.hash.slice(1);
  if (TABS.includes(tab) && tab !== state.tab) selectTab(tab);
});
setInterval(() => { if (!document.hidden) refresh(); }, 5000);
document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
