const CACHE = 'kagi-news-v2';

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
    if (!res.ok) return;
    await caches.open(CACHE).then((c) => c.put('api/categories', res.clone()));
    cats = await res.json();
  } catch {
    return;
  }
  await Promise.all(cats.map(async (cat) => {
    try {
      const res = await fetch(`api/batch/${encodeURIComponent(cat.file)}`, { signal: AbortSignal.timeout(10000) });
      if (res.ok) await caches.open(CACHE).then((c) => c.put(`api/batch/${encodeURIComponent(cat.file)}`, res));
    } catch {}
  }));
}

// キャッシュから応答したことをページに伝えるためのヘッダを足す。
// ページはこれを見てオフライン表示を出す
async function withFromCache(res) {
  const headers = new Headers(res.headers);
  headers.set('X-From-Cache', '1');
  return new Response(res.body, { status: res.status, statusText: res.statusText, headers });
}

// シェルは cache-first。裏で network に当たって新しければキャッシュを更新する
async function shellFetch(e) {
  const cached = await caches.match(e.request);
  const refresh = fetch(e.request).then((res) => {
    if (res.ok) {
      const copy = res.clone();
      caches.open(CACHE).then((c) => c.put(e.request, copy));
    }
    return res;
  }).catch(() => null);
  if (cached) {
    e.waitUntil(refresh);
    return cached;
  }
  const res = await refresh;
  if (res) return res;
  return new Response('オフライン', { status: 503, headers: { 'Content-Type': 'text/plain; charset=utf-8' } });
}

// API の GET は network-first。Mac がスリープ・tailnet不通のときは
// 接続エラーまで待たされるため短いタイムアウトを置く。
// 成功したらキャッシュを差し替え、失敗したら端末のキャッシュで応答する。
// workout-log の「/api/ をキャッシュしない」は端末ごとの同期データが前提の
// 規律で、本アプリのニュースはサーバー生成の共有データなので GET に限り例外とする
async function apiFetch(e) {
  let res;
  try {
    res = await fetch(e.request, { signal: AbortSignal.timeout(4000) });
  } catch {
    const cached = await caches.match(e.request);
    return cached ? withFromCache(cached) : new Response('オフライン', { status: 503 });
  }
  if (res.ok) {
    const copy = res.clone();
    caches.open(CACHE).then((c) => c.put(e.request, copy));
  }
  return res;
}

self.addEventListener('fetch', (e) => {
  if (e.request.method !== 'GET') return;
  const url = new URL(e.request.url);
  if (/\/api\//.test(url.pathname)) {
    e.respondWith(apiFetch(e));
  } else {
    e.respondWith(shellFetch(e));
  }
});
