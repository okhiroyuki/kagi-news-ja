'use strict';

let categories = [];
let current = null;
let currentClusters = [];
let currentIndex = -1;

const $tabs = document.getElementById('tabs');
const $list = document.getElementById('list');
const $detail = document.getElementById('detail');
const $detailBody = document.getElementById('detail-body');
const $offline = document.getElementById('offline-banner');
const $chaosBtn = document.getElementById('chaos-btn');
const $chaosOverlay = document.getElementById('chaos-overlay');
const $chaosPanel = document.getElementById('chaos-panel');

// 世界の緊張指数（World Tension Index）。0〜100 の日次スコアと、
// 日本語に翻訳された説明文。サーバーが未取得のときは null のまま非表示
let chaos = null;

function chaosLevel(score) {
  if (score >= 60) return 'high';
  if (score >= 30) return 'mid';
  return 'low';
}

function renderChaosButton() {
  $chaosBtn.hidden = !chaos;
  if (!chaos) return;
  $chaosBtn.classList.remove('low', 'mid', 'high');
  $chaosBtn.classList.add(chaosLevel(chaos.score));
  $chaosBtn.textContent = `緊張指数 ${chaos.score}`;
}

// 開閉状態を保ったまま説明文を再描画する（sw-fresh での裏更新用）
function renderChaosPanel() {
  if ($chaosOverlay.hidden || !chaos) return;
  $chaosPanel.replaceChildren();
  const desc = document.createElement('p');
  desc.className = 'chaos-desc';
  if (chaos.translated) {
    desc.textContent = chaos.description_ja;
  } else {
    desc.textContent = chaos.description;
    const tag = document.createElement('span');
    tag.className = 'untranslated';
    tag.textContent = '未翻訳';
    desc.appendChild(tag);
  }
  $chaosPanel.appendChild(desc);
  for (const d of chaos.drivers || []) {
    const a = document.createElement('a');
    a.href = d.url;
    a.target = '_blank';
    a.rel = 'noopener noreferrer';
    a.textContent = d.title;
    $chaosPanel.appendChild(a);
  }
}

// ダイアログの開閉。ボタンのタップで開き、ダイアログ以外の場所
// （オーバーレイ自体）のタップで閉じる。ダイアログ内のクリックは
// オーバーレイへのバブリングがあっても target が異なるので閉じない
function openChaos() {
  $chaosOverlay.hidden = false;
  $chaosBtn.setAttribute('aria-expanded', 'true');
  $chaosBtn.setAttribute('aria-label', '世界の緊張指数の説明を閉じる');
  renderChaosPanel();
}

function closeChaos() {
  $chaosOverlay.hidden = true;
  $chaosBtn.setAttribute('aria-expanded', 'false');
  $chaosBtn.setAttribute('aria-label', '世界の緊張指数の説明を開く');
}

$chaosBtn.addEventListener('click', () => {
  if ($chaosOverlay.hidden) openChaos();
  else closeChaos();
});

$chaosOverlay.addEventListener('click', (e) => {
  if (e.target === $chaosOverlay) closeChaos();
});

document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && !$chaosOverlay.hidden) closeChaos();
});

async function loadChaos() {
  let data;
  try {
    data = await fetchJSON(apiUrl('chaos'));
  } catch {
    return; // 取れない（オフライン等）ときは今の表示を保つ
  }
  chaos = data && data.last_updated ? data : null;
  renderChaosButton();
  renderChaosPanel();
}

// Service Worker からの裏更新結果。キャッシュ即返し（SWR）なので
// オフラインかどうかはヘッダではなくメッセージで判断する
let offline = false;
let lastBatchTs = 0;

function updateOfflineBanner(batchTs) {
  if (batchTs) lastBatchTs = batchTs;
  if (!offline) {
    $offline.hidden = true;
    return;
  }
  let when = '';
  if (lastBatchTs) {
    when = new Date(lastBatchTs * 1000).toLocaleString('ja-JP', {
      year: 'numeric', month: 'numeric', day: 'numeric',
      hour: 'numeric', minute: '2-digit',
    });
  }
  $offline.textContent = when
    ? `オフライン: ${when} のデータを表示中`
    : 'オフライン: 保存済みのデータを表示中';
  $offline.hidden = false;
}

async function fetchJSON(url, opts) {
  const res = await fetch(url, opts);
  if (!res.ok) throw new Error(`${res.status} ${url}`);
  return res.json();
}

// 裏更新が取れたときに表示中のデータを取り直す。prewarm の他カテゴリの
// 通知では再描画しない
let refreshTimer = 0;

function onSwMessage(e) {
  const d = e.data || {};
  if (d.type !== 'sw-fresh' && d.type !== 'sw-stale') return;
  const path = d.url ? new URL(d.url).pathname : '';
  // 緊張指数は他の表示とは独立。裏更新が取れたときだけ差し替える
  if (path === '/api/chaos') {
    if (d.type === 'sw-fresh') loadChaos();
    return;
  }
  const currentPath = current ? `/api/batch/${encodeURIComponent(current.file)}` : '';
  const relevant = path === '/api/categories' || path === currentPath;
  const wasOffline = offline;
  offline = d.type === 'sw-stale';
  updateOfflineBanner();
  if (!relevant) return;
  if (offline && wasOffline) return;
  if (!offline) {
    clearTimeout(refreshTimer);
    clearTimeout(probeTimer);
    refreshTimer = setTimeout(() => { refreshCurrentView(); }, 300);
  } else {
    scheduleRecoveryProbe();
  }
}

// オフライン判定のまま60秒ごとに categories を取りに行く。tailnet の到達性は
// navigator.onLine に反映されないため、ページが fetch を起こして SW の裏更新を
// 走らせ、成功（sw-fresh）でバナーが消える
let probeTimer = 0;

function scheduleRecoveryProbe() {
  clearTimeout(probeTimer);
  probeTimer = setTimeout(async () => {
    try {
      await fetchJSON(apiUrl('categories'));
    } catch {}
    if (offline) scheduleRecoveryProbe();
  }, 60000);
}

// タブと表示中のカテゴリ（一覧または詳細）を最新データで描画し直す。
// 詳細表示中は位置を保ったまま内容だけ差し替える
async function refreshCurrentView() {
  let cats;
  try {
    cats = await fetchJSON(apiUrl('categories'));
  } catch {
    return;
  }
  categories = cats;
  renderTabs();
  if (!current) return;
  const fresh = categories.find((c) => c.file === current.file);
  if (fresh) current = fresh;
  let clusters;
  try {
    clusters = await fetchJSON(apiUrl(`batch/${encodeURIComponent(current.file)}`));
  } catch {
    return;
  }
  currentClusters = clusters;
  loadReadSet();
  updateOfflineBanner(current.batch_ts);
  syncReadFromServer();
  if ($detail.hidden) {
    renderList();
  } else {
    // 裏更新での内容差し替え。読んでいる位置を保つ
    renderDetail(Math.min(currentIndex, currentClusters.length - 1), true);
  }
}

if ('serviceWorker' in navigator) {
  navigator.serviceWorker.addEventListener('message', onSwMessage);
}

// 呼び出しはすべて相対パス。ページが /news/ 配下でもどの base path でも動く
function apiUrl(path) {
  return 'api/' + path;
}

// 既読管理。localStorage にカテゴリ(file)ごとに「取得時の batch_ts と既読の
// cluster_number の配列」を保存する。クラスタ番号はバッチ内の通し番号に
// すぎないため、batch_ts とセットで持つ。バッチが更新されたら旧バッチの
// 既読は当てにならないので捨てて、新バッチは未読から始める
let readSet = new Set();

const READ_KEY_PREFIX = 'kagi-read:';

function saveReadSet() {
  if (!current) return;
  try {
    localStorage.setItem(READ_KEY_PREFIX + current.file, JSON.stringify({
      batch_ts: current.batch_ts,
      read: [...readSet],
    }));
  } catch {}
}

function loadReadSet() {
  readSet = new Set();
  if (!current) return;
  let saved = null;
  try {
    saved = JSON.parse(localStorage.getItem(READ_KEY_PREFIX + current.file));
  } catch {}
  if (!saved || saved.batch_ts !== current.batch_ts) {
    saveReadSet();
    return;
  }
  readSet = new Set(saved.read || []);
}

function markRead(clusterNumber) {
  if (readSet.has(clusterNumber)) return;
  readSet.add(clusterNumber);
  saveReadSet();
  pushReadSoon();
}

function toggleRead(clusterNumber) {
  if (readSet.has(clusterNumber)) readSet.delete(clusterNumber);
  else readSet.add(clusterNumber);
  saveReadSet();
  pushReadSoon();
}

// サーバー既読同期。localStorage を即時の正としつつ、サーバーにミラーする。
// 取得時は和集合でマージする（端末Aで既読にしたものを端末Bが消さないため）。
// 送信はデバウンスし、失敗したら dirty フラグを localStorage に残して
// 次回このカテゴリを開いたときに再送する。オフラインでも localStorage が
// 動く限り既読管理そのものは壊れない
const READ_DIRTY_PREFIX = 'kagi-read-dirty:';

function syncReadFromServer() {
  if (!current) return;
  const file = current.file;
  fetch(apiUrl(`read?category=${encodeURIComponent(file)}`))
    .then((r) => (r.ok ? r.json() : Promise.reject()))
    .then((remote) => {
      // 取得中にカテゴリやバッチが切り替わったら捨てる
      if (!current || current.file !== file || remote.batch_ts !== current.batch_ts) return;
      let merged = false;
      for (const n of remote.read || []) {
        if (!readSet.has(n)) {
          readSet.add(n);
          merged = true;
        }
      }
      if (merged) {
        saveReadSet();
        if ($detail.hidden) renderList();
        else renderDetail(Math.min(currentIndex, currentClusters.length - 1), true);
      }
    })
    .catch(() => {});
  // 前回送信に失敗していた今回は今の状態で再送する
  try {
    if (localStorage.getItem(READ_DIRTY_PREFIX + file) === '1') pushReadNow();
  } catch {}
  pushReadSoon();
}

let pushReadTimer = 0;

function pushReadSoon() {
  clearTimeout(pushReadTimer);
  pushReadTimer = setTimeout(pushReadNow, 500);
}

function pushReadNow() {
  if (!current) return;
  const file = current.file;
  const body = JSON.stringify({
    category: file,
    batch_ts: current.batch_ts,
    read: [...readSet],
  });
  fetch(apiUrl('read'), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body })
    .then((r) => {
      if (!r.ok) throw new Error(String(r.status));
      try { localStorage.setItem(READ_DIRTY_PREFIX + file, '0'); } catch {}
    })
    .catch(() => {
      try { localStorage.setItem(READ_DIRTY_PREFIX + file, '1'); } catch {}
    });
}

function topArticles(c, n) {
  return (c.articles || []).slice(0, n);
}

// [domain#n] 形式の出典マーカーを脚注風の番号に置き換えて描画する。
// 番号は要約内の出現順で振り、上付きリンクのホバーで出典ドメインを表示する。
// リンク先はそのドメインの n 番目の元記事。解決できなければリンクなしの番号を出す
const MARKER_RE = /\[([A-Za-z0-9.\-]+)#(\d+)\]/g;

function resolveMarkerLink(articles, domain, n) {
  let count = 0;
  for (const a of articles || []) {
    if (a.domain === domain) {
      count++;
      if (count === Number(n)) return a.link;
    }
  }
  return null;
}

function appendRichText(el, text, articles) {
  MARKER_RE.lastIndex = 0;
  const numbers = new Map();
  let seq = 0;
  let last = 0;
  let m;
  while ((m = MARKER_RE.exec(text)) !== null) {
    if (m.index > last) {
      el.appendChild(document.createTextNode(text.slice(last, m.index)));
    }
    const key = `${m[1]}#${m[2]}`;
    if (!numbers.has(key)) {
      seq++;
      numbers.set(key, seq);
    }
    const sup = document.createElement('sup');
    sup.className = 'ref';
    sup.title = m[1];
    const a = document.createElement('a');
    a.textContent = numbers.get(key);
    a.target = '_blank';
    a.rel = 'noopener noreferrer';
    const href = resolveMarkerLink(articles, m[1], m[2]);
    if (href) a.href = href;
    sup.appendChild(a);
    el.appendChild(sup);
    last = MARKER_RE.lastIndex;
  }
  if (last < text.length) {
    el.appendChild(document.createTextNode(text.slice(last)));
  }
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
  currentIndex = -1;
  // カテゴリ切替は履歴エントリを増やさず、今のエントリを一覧状態に差し替える
  history.replaceState({ view: 'list' }, '');
  renderTabs();
  $detail.hidden = true;
  $list.hidden = false;
  $list.replaceChildren();
  let clusters;
  try {
    clusters = await fetchJSON(apiUrl(`batch/${encodeURIComponent(cat.file)}`));
  } catch (e) {
    // オフラインで未保存のカテゴリに切り替えたときの表示
    currentClusters = [];
    updateOfflineBanner();
    $list.replaceChildren(...[`${cat.name} はオフラインで表示できるデータがまだありません`].map((msg) => {
      const li = document.createElement('li');
      li.className = 'offline-note';
      li.textContent = msg;
      return li;
    }));
    return;
  }
  currentClusters = clusters;
  loadReadSet();
  updateOfflineBanner(cat.batch_ts);
  syncReadFromServer();
  renderList();
}

// 一覧の描画のみを行う（データ取得と履歴操作は呼び出し側が担当）。
// SWRの裏更新後の再描画からも呼ぶ。各行の右端に既読トグルの丸チェックを置く
// （Kagi News 本家と同じ配置）。既読行はタイトルが薄くなる
function renderList() {
  $list.replaceChildren(...currentClusters.map((c, i) => {
    const li = document.createElement('li');
    const isRead = readSet.has(c.cluster_number);
    if (isRead) li.classList.add('is-read');
    const title = document.createElement('div');
    title.className = 'title';
    title.textContent = c.translated ? c.title_ja : c.title;
    if (current.translate && !c.translated) {
      const tag = document.createElement('span');
      tag.className = 'untranslated';
      tag.textContent = '未翻訳';
      title.appendChild(tag);
    }
    li.appendChild(title);
    const src = document.createElement('div');
    src.className = 'src';
    // shasetsu.jp 由来の記事は domain の代わりに新聞社名（publisher）を持つ
    src.textContent = `${topArticles(c, 1).map((a) => a.publisher || a.domain).join(', ')}・${(c.articles || []).length}記事`;
    li.appendChild(src);
    const toggle = document.createElement('button');
    toggle.type = 'button';
    toggle.className = 'read-toggle' + (isRead ? ' is-read' : '');
    toggle.setAttribute('aria-label', isRead ? '既読を解除' : '既読にする');
    toggle.innerHTML = '<svg viewBox="0 0 19 19" aria-hidden="true">'
      + '<path fill-rule="evenodd" clip-rule="evenodd" d="M10 18a8 8 0 100-16 8 8 0 000 16zm3.707-9.293a1 1 0 00-1.414-1.414L9 10.586 7.707 9.293a1 1 0 00-1.414 1.414l2 2a1 1 0 001.414 0l4-4z"/></svg>';
    toggle.addEventListener('click', (e) => {
      // 行クリック（詳細を開く）と区別する
      e.stopPropagation();
      toggleRead(c.cluster_number);
      const now = readSet.has(c.cluster_number);
      li.classList.toggle('is-read', now);
      toggle.classList.toggle('is-read', now);
      toggle.setAttribute('aria-label', now ? '既読を解除' : '既読にする');
    });
    li.appendChild(toggle);
    li.addEventListener('click', () => openDetail(i));
    return li;
  }));
}

// 詳細の描画のみを行う（履歴操作は呼び出し側が担当）。
// 詳細はカテゴリ内の記事を前後できる。端を超えたときの隣カテゴリへの移動は
// showDetailAt が担当し、ここでの一周は隣に移れないときのフォールバック。
// keepScroll は裏更新後の内容差し替え用で、読んでいる位置を維持する
function renderDetail(i, keepScroll) {
  const n = currentClusters.length;
  if (n === 0) return;
  currentIndex = ((i % n) + n) % n;
  const c = currentClusters[currentIndex];
  // 開いた（送った）クラスタを既読にする。一覧へ戻るときに反映される
  markRead(c.cluster_number);
  $list.hidden = true;
  $detail.hidden = false;
  if (!keepScroll) window.scrollTo({ top: 0 });
  document.getElementById('detail-pos').textContent = `${currentIndex + 1} / ${n}`;
  $detailBody.replaceChildren();

  const h2 = document.createElement('h2');
  h2.textContent = current.translate && c.translated ? c.title_ja : c.title;
  $detailBody.appendChild(h2);

  if (current.translate && c.translated) {
    const p = document.createElement('div');
    p.className = 'summary';
    appendRichText(p, stripTitleEcho(c.title_ja, c.summary_ja), c.articles);
    $detailBody.appendChild(p);
  } else if (current.translate) {
    const note = document.createElement('p');
    note.textContent = 'この記事はまだ翻訳されていません（英語で表示中）。';
    $detailBody.appendChild(note);
    const p = document.createElement('div');
    p.className = 'summary';
    appendRichText(p, c.summary, c.articles);
    $detailBody.appendChild(p);
  } else {
    // 翻訳しないカテゴリ（日本語で書かれている）は要約をそのまま出す
    const p = document.createElement('div');
    p.className = 'summary';
    appendRichText(p, c.summary, c.articles);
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
    a2.textContent = a.title ? `${a.publisher || a.domain}: ${a.title}` : a.link;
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

// 一覧から詳細へ入るときは履歴に積む。standalone のPWAは履歴が空のまま
// 戻るジェスチャーを使うとアプリ自体が閉じてしまうため、
// 詳細→一覧を「戻る」でたどれるようにしておく
function openDetail(i) {
  if (currentClusters.length === 0) return;
  renderDetail(i);
  history.pushState({ view: 'detail', index: currentIndex }, '');
}

// 詳細内の前後移動は今のエントリを差し替えるだけ。記事送りのたびに履歴が
// 増え続けないようにする。カテゴリの端を超えて送ったときは一周する代わりに
// 隣のカテゴリの先頭（後ろ送り）・末尾（前送り）の記事へ移る。
// 隣のカテゴリがない（端のカテゴリ）か、そのデータを取得できなければ
// 今までどおりカテゴリ内で一周する
let switchingCategory = false;

async function showDetailAt(i) {
  const n = currentClusters.length;
  if (n === 0) return;
  if (i < 0 || i >= n) {
    const next = neighborCategory(i >= n ? 1 : -1);
    if (next) {
      // 連打やキーリピートで隣カテゴリへの取得を重ねない
      if (switchingCategory) return;
      switchingCategory = true;
      const moved = await switchCategoryDetail(next, i >= n ? 0 : -1);
      switchingCategory = false;
      if (moved) return;
    }
    i = ((i % n) + n) % n;
  }
  renderDetail(i);
  history.replaceState({ view: 'detail', index: currentIndex }, '');
}

// 詳細を閉じずに隣のカテゴリへ移る。位置は index（0 は先頭、-1 は末尾）。
// データ取得に成功したときだけ true を返し、失敗時は呼び出し側で
// カテゴリ内一周にフォールバックさせる
async function switchCategoryDetail(cat, index) {
  let clusters;
  try {
    clusters = await fetchJSON(apiUrl(`batch/${encodeURIComponent(cat.file)}`));
  } catch {
    return false;
  }
  if (clusters.length === 0) return false;
  current = cat;
  currentClusters = clusters;
  loadReadSet();
  updateOfflineBanner(cat.batch_ts);
  syncReadFromServer();
  renderTabs();
  renderDetail(index);
  history.replaceState({ view: 'detail', index: currentIndex }, '');
  return true;
}

document.getElementById('back-btn').addEventListener('click', () => {
  // 履歴に詳細のエントリがあるなら「戻る」で返す（履歴と表示を一致させる）
  if (history.state && history.state.view === 'detail') {
    history.back();
  } else {
    showListView();
  }
});

// 履歴で一覧に戻るときの表示。一覧は再取得せず、詳細中に付けた既読を
// 反映して描画し直す。オフラインの注意書きを消さないよう、データがある
// ときだけ描画し直す
function showListView() {
  $detail.hidden = true;
  $list.hidden = false;
  currentIndex = -1;
  renderTabs();
  if (currentClusters.length > 0) renderList();
}

// 戻る・進むで表示を復元する。state が一覧（またはnull）なら一覧へ
window.addEventListener('popstate', (e) => {
  const s = e.state;
  if (s && s.view === 'detail' && current) {
    renderDetail(s.index);
  } else {
    showListView();
  }
});

document.getElementById('prev-btn').addEventListener('click', () => showDetailAt(currentIndex - 1));
document.getElementById('next-btn').addEventListener('click', () => showDetailAt(currentIndex + 1));

// 左右スワイプ: 一覧ではカテゴリ切替、詳細では記事の前後移動。
// 縦スクロールと区別するため、横成分が縦成分の2倍以上かつ60px超のときだけ反応する。
// touchend を待たず move の時点で発動する。画面端の戻るジェスチャーなどで
// システムにタッチを奪われると touchcancel が来て touchend が消えるため、
// touchend 待ちだとそのスワイプが無駄になる
// touch でなく pointer を使う理由: sw-fresh 経由の再描画で pointerdown の対象
// ノードが replaceChildren で外れると、以降の touch 系イベントは外れたノードに
// 届き main まで伝播しない。pointer は対象が外れた後も生きているノードへ
// 再ターゲットされるため、再描画が挟まってもスワイプが死なない
let swipePointerId = null, startX = 0, startY = 0;
const SWIPE_MIN_PX = 60;

// 条件を満たしていればスワイプを実行し、発動したかどうかを返す
function fireSwipe(dx, dy) {
  if (Math.abs(dx) < SWIPE_MIN_PX || Math.abs(dx) < Math.abs(dy) * 2) return false;
  if (dx < 0) {
    // 左スワイプ: 詳細では次の記事（端なら隣カテゴリへ）、一覧では次のカテゴリ
    if (!$detail.hidden) showDetailAt(currentIndex + 1);
    else {
      const next = neighborCategory(1);
      if (next) showCategory(next);
    }
  } else {
    if (!$detail.hidden) showDetailAt(currentIndex - 1);
    else {
      const prev = neighborCategory(-1);
      if (prev) showCategory(prev);
    }
  }
  return true;
}

document.querySelector('main').addEventListener('pointerdown', (e) => {
  if (e.pointerType !== 'touch') return;
  if (swipePointerId !== null) return; // 2本目の指は追跡しない
  swipePointerId = e.pointerId;
  startX = e.clientX;
  startY = e.clientY;
}, { passive: true });

document.querySelector('main').addEventListener('pointermove', (e) => {
  if (e.pointerId !== swipePointerId) return;
  // 発動したら同じタッチでは判定しない
  if (fireSwipe(e.clientX - startX, e.clientY - startY)) {
    swipePointerId = null;
  }
}, { passive: true });

// ネイティブスクロールや画面端の戻るジェスチャーに取られたときは
// pointercancel が来る。発動済みなら swipePointerId はもう null なので無視される
document.querySelector('main').addEventListener('pointercancel', () => {
  swipePointerId = null;
}, { passive: true });

document.querySelector('main').addEventListener('pointerup', (e) => {
  if (e.pointerId !== swipePointerId) return;
  swipePointerId = null;
  fireSwipe(e.clientX - startX, e.clientY - startY);
}, { passive: true });

// Mac での検証用に ←/→ キーでも同じ動きにする
document.addEventListener('keydown', (e) => {
  if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
  if (!$detail.hidden) {
    showDetailAt(currentIndex + (e.key === 'ArrowRight' ? 1 : -1));
  } else {
    const next = neighborCategory(e.key === 'ArrowRight' ? 1 : -1);
    if (next) showCategory(next);
  }
});

function neighborCategory(step) {
  const idx = categories.findIndex((c) => current && c.file === current.file);
  if (idx < 0) return null;
  return categories[idx + step] || null;
}

// 一部の訳文は summary の先頭に見出しの言い換えを含めてくる。同じ文が2回続けて
// 読めないように、title と一致する先頭部分を落とす
function stripTitleEcho(titleJa, summaryJa) {
  if (titleJa && summaryJa.startsWith(titleJa)) {
    return summaryJa.slice(titleJa.length).replace(/^[\s]+/, '');
  }
  return summaryJa;
}

// データが古ければサーバーに更新をかけ、完了を待って再描画する。
// プル・トゥ・リフレッシュや再読み込みの1回の操作で「キャッシュ読み込み +
// サーバー更新 + 再描画」が全部済むようにするための機構。毎日0:30の
// スケジューラがあるので、ここは12時間以上古いデータの取りこぼし
// （Kagi側の発行遅れ、Mac起床直後の起動など）を拾うのが役目。
// サーバー側の二重実行は tryStartRefresh が弾き、再発火は30分に1回までに抑える
const STALE_MS = 12 * 3600 * 1000;
const AUTO_REFRESH_DAMP_MS = 30 * 60 * 1000;

function newestBatchTs() {
  let newest = 0;
  for (const c of categories) if (c.batch_ts > newest) newest = c.batch_ts;
  return newest;
}

async function autoRefreshIfStale() {
  if (offline) return;
  if (Date.now() - newestBatchTs() * 1000 < STALE_MS) return;
  let last = 0;
  try { last = Number(localStorage.getItem('kagi-auto-refreshed-at') || 0); } catch {}
  if (Date.now() - last < AUTO_REFRESH_DAMP_MS) return;
  try { localStorage.setItem('kagi-auto-refreshed-at', String(Date.now())); } catch {}
  try {
    await fetchJSON(apiUrl('refresh'), { method: 'POST' });
  } catch {
    return;
  }
  // status / categories は SW のキャッシュに捕まるので、ダミーのクエリで
  // 素のネットワークに当てて進捗を見る。完了検出後の再描画は SWR の
  // sw-fresh 経路に任せて収束させる
  const deadline = Date.now() + 15 * 60 * 1000;
  while (Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, 15000));
    let state;
    try {
      state = (await fetchJSON(apiUrl('status') + `?t=${Date.now()}`)).state;
    } catch {
      return;
    }
    if (state === 'idle') {
      refreshCurrentView();
      return;
    }
  }
}

async function init() {
  try {
    categories = await fetchJSON(apiUrl('categories'));
  } catch (e) {
    // サーバーに届かずキャッシュもない状態（初回はオフラインで開けない）。
    // 白画面にせず、どうすれば読めるようになるかを示す
    currentClusters = [];
    $list.replaceChildren(...['サーバーに接続できず、保存データもありません。オンラインで一度開くと全カテゴリが保存されます'].map((msg) => {
      const li = document.createElement('li');
      li.className = 'offline-note';
      li.textContent = msg;
      return li;
    }));
    history.replaceState({ view: 'list' }, '');
    history.pushState({ view: 'list' }, '');
    return;
  }
  renderTabs();
  const first = categories[0];
  if (first) await showCategory(first);
  loadChaos();
  // 常に1つ手前に履歴エントリを残す。一覧表示中に戻るジェスチャーをしても
  // アプリが閉じず、同じ一覧に戻るだけになる
  history.replaceState({ view: 'list' }, '');
  history.pushState({ view: 'list' }, '');
  prewarmBatches();
  autoRefreshIfStale();
}

// 未訪問カテゴリのバッチもキャッシュに取り込む。ニュースは1日1回の更新なので、
// 12時間に1回だけ全カテゴリを再取得して鮮新化する（訪問のたびに全取得しない）
async function prewarmBatches() {
  const now = Date.now();
  let last = 0;
  try { last = Number(localStorage.getItem('kagi-prewarmed-at') || 0); } catch {}
  if (now - last < 12 * 3600 * 1000) return;
  try { localStorage.setItem('kagi-prewarmed-at', String(now)); } catch {}
  for (const cat of categories) {
    if (current && cat.file === current.file) continue;
    try {
      await fetchJSON(apiUrl(`batch/${encodeURIComponent(cat.file)}`));
    } catch {}
  }
  // 緊張指数もオフライン読めるようにキャッシュへ取り込む
  try { await fetchJSON(apiUrl('chaos')); } catch {}
}

init();

if ('serviceWorker' in navigator) {
  navigator.serviceWorker.register('sw.js');
}
