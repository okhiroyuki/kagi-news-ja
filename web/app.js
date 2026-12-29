'use strict';

let categories = [];
let current = null;

const $tabs = document.getElementById('tabs');
const $list = document.getElementById('list');
const $detail = document.getElementById('detail');
const $detailBody = document.getElementById('detail-body');
const $refreshBtn = document.getElementById('refresh-btn');
const $refreshState = document.getElementById('refresh-state');

async function fetchJSON(url, opts) {
  const res = await fetch(url, opts);
  if (!res.ok) throw new Error(`${res.status} ${url}`);
  return res.json();
}

function topArticles(c, n) {
  return (c.articles || []).slice(0, n);
}

function renderTabs() {
  $tabs.replaceChildren(...categories.map((cat) => {
    const b = document.createElement('button');
    b.type = 'button';
    b.textContent = cat.name;
    if (current && current.file === cat.file) b.classList.add('active');
    b.addEventListener('click', () => showCategory(cat));
    return b;
  }));
  const active = $tabs.querySelector('.active');
  if (active) active.scrollIntoView({ block: 'nearest', inline: 'nearest' });
}

async function showCategory(cat) {
  current = cat;
  renderTabs();
  $detail.hidden = true;
  $list.hidden = false;
  $list.replaceChildren();
  const clusters = await fetchJSON(`/api/batch/${encodeURIComponent(cat.file)}`);
  $list.replaceChildren(...clusters.map((c) => {
    const li = document.createElement('li');
    const title = document.createElement('div');
    title.textContent = c.translated ? c.title_ja : c.title;
    if (!c.translated) {
      const tag = document.createElement('span');
      tag.className = 'untranslated';
      tag.textContent = '未翻訳';
      title.appendChild(tag);
    }
    li.appendChild(title);
    const src = document.createElement('div');
    src.className = 'src';
    src.textContent = `${topArticles(c, 1).map((a) => a.domain).join(', ')}・${(c.articles || []).length}記事`;
    li.appendChild(src);
    li.addEventListener('click', () => showDetail(c));
    return li;
  }));
}

function showDetail(c) {
  $list.hidden = true;
  $detail.hidden = false;
  $detailBody.replaceChildren();

  const h2 = document.createElement('h2');
  h2.textContent = c.translated ? c.title_ja : c.title;
  $detailBody.appendChild(h2);

  if (c.translated) {
    const p = document.createElement('div');
    p.className = 'summary';
    p.textContent = c.summary_ja;
    $detailBody.appendChild(p);
  } else {
    const note = document.createElement('p');
    note.textContent = 'この記事はまだ翻訳されていません（英語で表示中）。';
    $detailBody.appendChild(note);
    const p = document.createElement('div');
    p.className = 'summary';
    p.textContent = c.summary;
    $detailBody.appendChild(p);
  }

  const sources = document.createElement('div');
  sources.className = 'sources';
  const sourcesTitle = document.createElement('h3');
  sourcesTitle.textContent = '元記事（原文リンク）';
  sources.appendChild(sourcesTitle);
  for (const a of topArticles(c, 5)) {
    const a2 = document.createElement('a');
    a2.href = a.link;
    a2.target = '_blank';
    a2.rel = 'noopener noreferrer';
    a2.textContent = a.title ? `${a.domain}: ${a.title}` : a.link;
    sources.appendChild(a2);
  }
  $detailBody.appendChild(sources);

  if (c.translated) {
    const raw = document.createElement('details');
    raw.className = 'raw-english';
    const sum = document.createElement('summary');
    sum.textContent = '英語の要約を表示';
    const pre = document.createElement('div');
    pre.className = 'summary';
    pre.textContent = c.summary;
    raw.appendChild(sum);
    raw.appendChild(pre);
    $detailBody.appendChild(raw);
  }
}

document.getElementById('back-btn').addEventListener('click', () => {
  $detail.hidden = true;
  $list.hidden = false;
});

// 左右スワイプでカテゴリを切り替える（Android の PWA での操作を想定）。
// 縦スクロールと区別するため、横成分が縦成分の2倍以上かつ60px超のときだけ反応する
let touchX = 0, touchY = 0, tracking = false;
document.querySelector('main').addEventListener('touchstart', (e) => {
  if (e.touches.length !== 1 || !$detail.hidden) return;
  touchX = e.touches[0].clientX;
  touchY = e.touches[0].clientY;
  tracking = true;
}, { passive: true });

document.querySelector('main').addEventListener('touchend', (e) => {
  if (!tracking) return;
  tracking = false;
  const dx = e.changedTouches[0].clientX - touchX;
  const dy = e.changedTouches[0].clientY - touchY;
  if (Math.abs(dx) < 60 || Math.abs(dx) < Math.abs(dy) * 2) return;
  const next = neighborCategory(dx < 0 ? 1 : -1);
  if (next) showCategory(next);
}, { passive: true });

// Mac での検証用に ←/→ キーでもカテゴリを切り替えられるようにする
document.addEventListener('keydown', (e) => {
  if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
  if (!$detail.hidden) return;
  const next = neighborCategory(e.key === 'ArrowRight' ? 1 : -1);
  if (next) showCategory(next);
});

function neighborCategory(step) {
  const idx = categories.findIndex((c) => current && c.file === current.file);
  if (idx < 0) return null;
  return categories[idx + step] || null;
}

$refreshBtn.addEventListener('click', async () => {
  $refreshBtn.disabled = true;
  try {
    await fetchJSON('/api/refresh', { method: 'POST' });
  } catch (e) {
    $refreshState.textContent = `失敗: ${e.message}`;
  } finally {
    $refreshBtn.disabled = false;
  }
});

async function init() {
  categories = await fetchJSON('/api/categories');
  renderTabs();
  const first = categories[0];
  if (first) await showCategory(first);
}

init();

if ('serviceWorker' in navigator) {
  navigator.serviceWorker.register('/sw.js');
}
