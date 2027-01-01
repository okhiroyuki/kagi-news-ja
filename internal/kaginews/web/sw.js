const CACHE = 'kagi-news-v13';

// サーバー（Mac上のlaunchd）が落ちていてもニュースが読めるのが目的。
// シェルは precache して cache-first、API の GET は network-first で
// 失敗時にキャッシュへフォールバックする。POST（api/refresh）は対象外
const SHELL = [
  './',
  'static/app.js',
  'static/style.css',
  'static/icon.svg',
  'manifest.json',
];

self.addEventListener('install', (e) => {
  e.waitUntil(
    caches.open(CACHE).then((c) => c.addAll(SHELL)).then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (e) => {
  e.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k)))
    ).then(() => self.clients.claim())
    .then(() => precacheData())
  );
});

// 全カテゴリのデータを一括でキャッシュに取り込む。activate 時に走らせることで、
// SW更新後の1回のオンライン訪問で全カテゴリがオフラインで読めるようになる。
// 日次の鮮新化はページ側の prewarm（app.js）が担う
async function precacheData() {
  let cats;
  try {
    const res = await fetch('api/categories', { signal: AbortSignal.timeout(4000) });
    if (!res.ok) {
      console.warn('kagi-news precache: categories not ok');
      return;
    }
    await caches.open(CACHE).then((c) => c.put('api/categories', res.clone()));
    cats = await res.json();
  } catch (e) {
    console.warn('kagi-news precache: categories failed', e);
    return;
  }
  await Promise.all(cats.map(async (cat) => {
    try {
      const res = await fetch(`api/batch/${encodeURIComponent(cat.file)}`, { signal: AbortSignal.timeout(10000) });
      if (res.ok) await caches.open(CACHE).then((c) => c.put(`api/batch/${encodeURIComponent(cat.file)}`, res));
      else console.warn('kagi-news precache: batch not ok', cat.file);
    } catch (e) {
      console.warn('kagi-news precache: batch failed', cat.file, e);
    }
  }));
  // 世界の緊張指数もオフライン用に取り込む
  try {
    const res = await fetch('api/chaos', { signal: AbortSignal.timeout(4000) });
    if (res.ok) await caches.open(CACHE).then((c) => c.put('api/chaos', res.clone()));
    else console.warn('kagi-news precache: chaos not ok');
  } catch (e) {
    console.warn('kagi-news precache: chaos failed', e);
  }
}

// キャッシュから応答したことをページに伝えるためのヘッダを足す。
// ページはこれを見てオフライン表示を出す
async function withFromCache(res) {
  const headers = new Headers(res.headers);
  headers.set('X-From-Cache', '1');
  return new Response(res.body, { status: res.status, statusText: res.statusText, headers });
}

// シェルは cache-first。裏で network に当たって新しければキャッシュを更新し、
// 内容が変わったときだけ apiFetch と同じ規律で sw-fresh を送る
async function shellFetch(e) {
  const cached = await caches.match(e.request);
  const refresh = (async () => {
    try {
      const res = await fetch(e.request);
      if (!res.ok) return res; // 5xx・404ではキャッシュを温め直さない
      const copy = res.clone();
      const fresh = await res.text();
      const oldText = cached ? await cached.text() : null;
      // 初回取得時（cached 無し）は静かにキャッシュへ入れるだけ
      if (oldText !== null && fresh === oldText) return res;
      await caches.open(CACHE).then((c) => c.put(e.request, copy));
      if (oldText !== null) notifyClients({ type: 'sw-fresh', url: e.request.url });
      return res;
    } catch {
      notifyClients({ type: 'sw-stale', url: e.request.url });
      return null;
    }
  })();
  if (cached) {
    e.waitUntil(refresh);
    return cached;
  }
  const res = await refresh;
  if (res) return res;
  return new Response('オフライン', { status: 503, headers: { 'Content-Type': 'text/plain; charset=utf-8' } });
}

// API の GET は cache-first（stale-while-revalidate）。ニュースは1日1回更新なので
// 表示をネットワークに待たせず、キャッシュを即返して裏で再取得する。
// workout-log と同じ「起動・再読み込みはネットワークを待たない」方針。
// 裏更新の結果は sw-fresh / sw-stale メッセージでページに伝える
async function apiFetch(e) {
  const cached = await caches.match(e.request);
  if (!cached) {
    try {
      const res = await fetch(e.request, { signal: AbortSignal.timeout(4000) });
      if (res.ok) {
        const copy = res.clone();
        caches.open(CACHE).then((c) => c.put(e.request, copy));
      }
      return res;
    } catch {
      return new Response('オフライン', { status: 503 });
    }
  }
  e.waitUntil((async () => {
    try {
      const res = await fetch(e.request, { signal: AbortSignal.timeout(4000) });
      if (!res.ok) return; // 5xx・404ではキャッシュを温め直さない
      const copy = res.clone();
      const fresh = await res.text();
      const old = await caches.match(e.request);
      const oldText = old ? await old.text() : null;
      // 中身が変わらない限り sw-fresh を出さない。ページは sw-fresh を受けて
      // 再取得するため、無条件に出すと「再取得→sw-fresh→再取得」のループに
      // なり、詳細表示中は再描画のたびにスクロールが最上部へ戻される
      if (fresh === oldText) return;
      await caches.open(CACHE).then((c) => c.put(e.request, copy));
      notifyClients({ type: 'sw-fresh', url: e.request.url });
    } catch {
      notifyClients({ type: 'sw-stale', url: e.request.url });
    }
  })());
  return cached;
}

function notifyClients(msg) {
  self.clients.matchAll({ includeUncontrolled: true }).then((cs) => {
    for (const c of cs) c.postMessage(msg);
  });
}

self.addEventListener('fetch', (e) => {
  if (e.request.method !== 'GET') return;
  const url = new URL(e.request.url);
  if (/\/api\//.test(url.pathname)) {
    // 既読同期は常に最新が必要。stale-while-revalidateに乗せると古い既読が
    // 返って端末間同期にリロードが要るため、キャッシュせず素通しする
    if (/\/api\/read(\?|$)/.test(url.pathname)) return;
    e.respondWith(apiFetch(e));
  } else {
    e.respondWith(shellFetch(e));
  }
});
