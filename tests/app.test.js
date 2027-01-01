import { readFileSync } from 'node:fs';
import { describe, it, expect, vi } from 'vitest';

// internal/kaginews/web/app.js はクラシックスクリプトで import 時に init() が走る。
// そこで jsdom に最小限の DOM を用意し、fetch を URL ルーティングするスタブに
// 差し替えた上でモジュールを読み込み直し、DOM で黒盒的に検証する

const FIXTURE = `
<header>
  <h1>kagi-news-ja</h1>
  <button id="chaos-btn" class="chaos-btn" type="button" hidden aria-expanded="false"></button>
</header>
<main>
  <nav id="tabs"></nav>
  <ul id="list"></ul>
  <section id="detail" hidden>
    <div id="detail-pos"></div>
    <button id="back-btn"></button>
    <button id="prev-btn"></button>
    <button id="next-btn"></button>
    <div id="detail-body"></div>
  </section>
  <div id="offline-banner" hidden></div>
  <div id="update-banner" hidden></div>
  <div id="chaos-overlay" hidden>
    <div id="chaos-panel" role="dialog" aria-label="世界の緊張指数の説明"></div>
  </div>
</main>`;

const FRESH_TS = Math.floor(Date.now() / 1000);
const STALE_TS = FRESH_TS - 13 * 3600;

const CATEGORIES = (batchTs) => [
  { name: 'World', file: 'world.json', translate: true, batch_ts: batchTs },
  { name: 'Japan', file: 'japan.json', translate: false, batch_ts: batchTs },
];

const WORLD_CLUSTERS = [
  {
    cluster_number: 1,
    translated: true,
    title: 'Original One',
    title_ja: '翻訳見出し',
    summary: 'Original summary [example.com#1] and [other.com#2].',
    summary_ja: '翻訳見出し 翻訳本文 [example.com#1] つづき [other.com#2]',
    articles: [
      { title: 'A1', link: 'https://example.com/a1', domain: 'example.com', date: '2026-01-01' },
      { title: 'B1', link: 'https://other.com/b1', domain: 'other.com', date: '2026-01-01' },
    ],
  },
  {
    cluster_number: 2,
    translated: false,
    title: 'Original Two',
    summary: 'Two summary',
    articles: [
      { title: 'C1', link: 'https://news.com/c1', domain: 'news.com', date: '2026-01-01' },
    ],
  },
];

const JAPAN_CLUSTERS = [
  {
    cluster_number: 1,
    translated: false,
    title: '日本語の記事',
    summary: '日本語の要約 [japan.com#1]',
    articles: [
      { title: 'J1', link: 'https://japan.com/j1', domain: 'japan.com', date: '2026-01-01' },
    ],
  },
];

const CHAOS = {
  score: 62,
  description: 'The main driver is the U.S. strike on Cuban facilities.',
  description_ja: '主な要因はキューバ軍事施設への米軍攻撃。',
  translated: true,
  last_updated: '2026-12-30T12:00:11.757Z',
  drivers: [
    { title: 'U.S. defends Havana strikes', url: 'https://news.kagi.com/world/x' },
  ],
};

// bootApp: DOM とスタブを用意して app.js を読み込み、init の完了を待つ。
// 戻り値の calls には fetch の (url, opts) が記録される。
// keepStorage は localStorage を消さずに起動し直すためのオプションで、
// 既読データを引き継いだ状態でのバッチ更新・再起動の再現に使う
async function bootApp({ batchTs = FRESH_TS, keepStorage = false, chaos: chaosData = CHAOS } = {}) {
  chaos = chaosData;
  document.body.innerHTML = FIXTURE;
  if (!keepStorage) localStorage.clear();
  window.scrollTo = vi.fn();
  // jsdom は scrollIntoView を実装していない
  Element.prototype.scrollIntoView = vi.fn();
  Object.defineProperty(navigator, 'serviceWorker', {
    value: Object.assign(new EventTarget(), { register: vi.fn() }),
    configurable: true,
  });

  const batches = { 'world.json': WORLD_CLUSTERS, 'japan.json': JAPAN_CLUSTERS };
  const calls = [];
  globalThis.fetch = vi.fn(async (url, opts) => {
    calls.push({ url: String(url), opts });
    const u = String(url);
    if (u.includes('api/categories')) {
      return { ok: true, json: async () => CATEGORIES(batchTs) };
    }
    if (u.includes('api/chaos')) {
      return { ok: true, json: async () => chaos ?? null };
    }
    const m = u.match(/api\/batch\/(.+)$/);
    if (m) {
      const file = decodeURIComponent(m[1]);
      if (file in batches) return { ok: true, json: async () => batches[file] };
      return { ok: false, json: async () => ({}) };
    }
    if (u.includes('api/status')) {
      return { ok: true, json: async () => ({ state: 'idle', last_result: '' }) };
    }
    if (u.includes('api/refresh')) {
      return { ok: true, json: async () => ({ state: 'started' }) };
    }
    return { ok: false, json: async () => ({}) };
  });

  vi.resetModules();
  await import('../internal/kaginews/web/app.js');
  await vi.waitFor(() => {
    expect(document.getElementById('tabs').children.length).toBe(2);
  });
  return { calls };
}

const $ = (sel) => document.querySelector(sel);
const $$ = (sel) => [...document.querySelectorAll(sel)];

let chaos = CHAOS;

function swipe(pointerId, fromX, toX) {
  const main = $('main');
  const down = new Event('pointerdown');
  Object.assign(down, { pointerType: 'touch', pointerId, clientX: fromX, clientY: 100 });
  main.dispatchEvent(down);
  const move = new Event('pointermove');
  Object.assign(move, { pointerId, clientX: toX, clientY: 100 });
  main.dispatchEvent(move);
}

function keyArrow(key) {
  document.dispatchEvent(new KeyboardEvent('keydown', { key }));
}

function postRefreshCalls(calls) {
  return calls.filter((c) => c.url.includes('api/refresh') && c.opts?.method === 'POST');
}

describe('internal/kaginews/web/app.js', () => {
  it('初期描画: タブと一覧が組み立てられ、ステールでないなら自動更新しない', async () => {
    const { calls } = await bootApp();

    const tabs = $$('#tabs button').map((b) => b.textContent);
    expect(tabs).toEqual(['World', 'Japan']);

    const items = $$('#list li');
    expect(items).toHaveLength(2);
    // 翻訳済みクラスタは日本語見出しを優先する
    expect(items[0].querySelector('div').textContent).toBe('翻訳見出し');
    // 未翻訳クラスタには未翻訳タグが付く
    expect(items[1].querySelector('div').textContent).toContain('Original Two');
    expect(items[1].querySelector('.untranslated')).toBeTruthy();
    expect(items[1].querySelector('.src').textContent).toContain('news.com・1記事');

    expect(postRefreshCalls(calls)).toHaveLength(0);
  });

  it('タブ切替: 翻訳しないカテゴリは原文をそのまま出す', async () => {
    await bootApp();
    $$('#tabs button')[1].click();
    await vi.waitFor(() => {
      expect($$('#list li')[0].querySelector('div').textContent).toBe('日本語の記事');
    });
    expect($$('#list li')[0].querySelector('.untranslated')).toBeNull();
    expect($$('#list li')[0].querySelector('.src').textContent).toContain('japan.com・1記事');
  });

  it('詳細表示: 見出しエコーの除去と出典マーカーの脚注化', async () => {
    await bootApp();
    $$('#list li')[0].click();
    await vi.waitFor(() => {
      expect($('#detail').hidden).toBe(false);
    });

    expect($('#detail-pos').textContent).toBe('1 / 2');
    expect($('#detail-body h2').textContent).toBe('翻訳見出し');

    // summary の先頭から見出しの言い換え(タイトルエコー)が落ちている
    const p = $('#detail-body .summary');
    expect(p.textContent).toMatch(/^翻訳本文\s*1\s*つづき\s*2$/);

    // 出典マーカーは番号付きの sup になり、解決できるものだけリンクを持つ
    const refs = $$('#detail-body sup.ref');
    expect(refs).toHaveLength(2);
    expect(refs[0].querySelector('a').getAttribute('href')).toBe('https://example.com/a1');
    expect(refs[0].title).toBe('example.com');
    expect(refs[1].querySelector('a').getAttribute('href')).toBeNull();
    expect(refs[1].title).toBe('other.com');

    // 元記事リンクと英語要約の折りたたみ
    const sources = $$('#detail-body .sources a');
    expect(sources[0].getAttribute('href')).toBe('https://example.com/a1');
    expect(sources[0].textContent).toBe('example.com: A1');
    const raw = $('#detail-body .raw-english');
    expect(raw).toBeTruthy();
    expect(raw.querySelector('.summary').textContent).toContain('[example.com#1]');
  });

  it('記事送り: 詳細内で前後し、端を超えると隣カテゴリへ移る', async () => {
    await bootApp();
    $$('#list li')[0].click();
    await vi.waitFor(() => {
      expect($('#detail').hidden).toBe(false);
    });

    keyArrow('ArrowRight');
    await vi.waitFor(() => {
      expect($('#detail-pos').textContent).toBe('2 / 2');
    });

    // World の末尾から右送り → Japan の先頭へ
    keyArrow('ArrowRight');
    await vi.waitFor(() => {
      expect($('#detail-pos').textContent).toBe('1 / 1');
    });
    expect($('#detail-body h2').textContent).toBe('日本語の記事');

    // Japan の先頭から左送り → World の末尾へ戻る
    keyArrow('ArrowLeft');
    await vi.waitFor(() => {
      expect($('#detail-pos').textContent).toBe('2 / 2');
    });
    expect($('#detail-body h2').textContent).toBe('Original Two');
  });

  it('スワイプ: 一覧での左スワイプで次のカテゴリへ切替る', async () => {
    await bootApp();
    swipe(7, 200, 110);
    await vi.waitFor(() => {
      expect($$('#list li')[0].querySelector('div').textContent).toBe('日本語の記事');
    });
    // 切替後のタブは移動先がアクティブになる
    expect($('#tabs .active').textContent).toBe('Japan');
  });

  it('シェル更新バナー: 非 API の sw-fresh で表示され API のメッセージでは動かない', async () => {
    await bootApp();
    const sw = navigator.serviceWorker;
    // API の裏更新ではバナーを出さない（オフライン表示の管轄）
    sw.dispatchEvent(
      new MessageEvent('message', {
        data: { type: 'sw-fresh', url: 'https://x.test/api/batch/world.json' },
      }),
    );
    expect($('#update-banner').hidden).toBe(true);
    // シェル（index.html・CSS・app.js）の裏更新で表示する
    sw.dispatchEvent(
      new MessageEvent('message', {
        data: { type: 'sw-fresh', url: 'https://x.test/static/app.js' },
      }),
    );
    await vi.waitFor(() => {
      expect($('#update-banner').hidden).toBe(false);
    });
  });

  it('オフラインバナー: sw-stale で表示され sw-fresh で消える', async () => {
    await bootApp();
    const sw = navigator.serviceWorker;
    sw.dispatchEvent(
      new MessageEvent('message', {
        data: { type: 'sw-stale', url: 'https://x.test/api/batch/world.json' },
      }),
    );
    await vi.waitFor(() => {
      expect($('#offline-banner').hidden).toBe(false);
    });
    expect($('#offline-banner').textContent).toContain('オフライン');

    sw.dispatchEvent(
      new MessageEvent('message', {
        data: { type: 'sw-fresh', url: 'https://x.test/api/batch/world.json' },
      }),
    );
    await vi.waitFor(() => {
      expect($('#offline-banner').hidden).toBe(true);
    });
  });

  it('自動更新: データが12時間以上古いと api/refresh を POST する', async () => {
    // 完了待ちの進捗ポーリングは 15 秒間隔のため待たず、POST されたことだけを
    // 確認して終わる(背景のタイマーはテスト終了後に破棄される)
    const { calls } = await bootApp({ batchTs: STALE_TS });
    await vi.waitFor(() => {
      expect(postRefreshCalls(calls).length).toBeGreaterThan(0);
    });
    expect(postRefreshCalls(calls)[0].url).toContain('api/refresh');
  });

  it('既読: 詳細を開くと既読になり、一覧に戻るとチェックが付く', async () => {
    await bootApp();
    const btn = $$('#list li')[0].querySelector('.read-toggle');
    expect(btn).toBeTruthy();
    expect(btn.classList.contains('is-read')).toBe(false);

    $$('#list li')[0].click();
    await vi.waitFor(() => {
      expect($('#detail').hidden).toBe(false);
    });
    $('#back-btn').click();
    await vi.waitFor(() => {
      expect($('#list').hidden).toBe(false);
    });
    expect($$('#list li')[0].classList.contains('is-read')).toBe(true);
    expect($$('#list li')[0].querySelector('.read-toggle.is-read')).toBeTruthy();
    expect($$('#list li')[1].classList.contains('is-read')).toBe(false);
    expect(JSON.parse(localStorage.getItem('kagi-read:world.json')).read).toEqual([1]);
  });

  it('既読トグル: 右端の丸チェックで既読/未読を切り替える。詳細は開かない', async () => {
    await bootApp();
    const btn = $$('#list li')[0].querySelector('.read-toggle');
    btn.click();
    await vi.waitFor(() => {
      expect($$('#list li')[0].classList.contains('is-read')).toBe(true);
    });
    // stopPropagation の確認: 丸チェックのクリックでは詳細を開かない
    expect($('#detail').hidden).toBe(true);
    expect(btn.getAttribute('aria-label')).toBe('既読を解除');
    expect(JSON.parse(localStorage.getItem('kagi-read:world.json')).read).toEqual([1]);

    btn.click();
    expect($$('#list li')[0].classList.contains('is-read')).toBe(false);
    expect(btn.getAttribute('aria-label')).toBe('既読にする');
    expect(JSON.parse(localStorage.getItem('kagi-read:world.json')).read).toEqual([]);
  });

  it('既読維持: 同じバッチなら再起動後も既読が残る', async () => {
    await bootApp();
    $$('#list li')[0].querySelector('.read-toggle').click();
    expect(JSON.parse(localStorage.getItem('kagi-read:world.json'))).toEqual({
      batch_ts: FRESH_TS,
      read: [1],
    });

    await bootApp({ batchTs: FRESH_TS, keepStorage: true });
    expect($$('#list li')[0].classList.contains('is-read')).toBe(true);
    expect($$('#list li')[1].classList.contains('is-read')).toBe(false);
  });

  it('既読リセット: バッチが更新されると旧バッチの既読は破棄される', async () => {
    await bootApp({ batchTs: FRESH_TS - 100 });
    $$('#list li')[0].querySelector('.read-toggle').click();
    expect($$('#list li')[0].classList.contains('is-read')).toBe(true);

    await bootApp({ batchTs: FRESH_TS, keepStorage: true });
    expect($$('#list li')[0].classList.contains('is-read')).toBe(false);
    expect($$('#list li')[1].classList.contains('is-read')).toBe(false);
    expect(JSON.parse(localStorage.getItem('kagi-read:world.json')).read).toEqual([]);
  });

  it('既読: 詳細内の記事送りでも既読になる', async () => {
    await bootApp();
    $$('#list li')[0].click();
    await vi.waitFor(() => {
      expect($('#detail').hidden).toBe(false);
    });
    keyArrow('ArrowRight');
    await vi.waitFor(() => {
      expect($('#detail-pos').textContent).toBe('2 / 2');
    });
    $('#back-btn').click();
    await vi.waitFor(() => {
      expect($('#list').hidden).toBe(false);
    });
    expect($$('#list li')[0].classList.contains('is-read')).toBe(true);
    expect($$('#list li')[1].classList.contains('is-read')).toBe(true);
    expect(JSON.parse(localStorage.getItem('kagi-read:world.json')).read).toEqual([1, 2]);
  });
});

describe('世界の緊張指数（chaos）', () => {
  it('ヘッダー右上にスコアを出し、タップでダイアログを開く', async () => {
    await bootApp();
    const btn = $('#chaos-btn');
    await vi.waitFor(() => {
      expect(btn.hidden).toBe(false);
    });
    expect(btn.textContent).toBe('緊張指数 62');
    expect(btn.className).toContain('chaos-btn'); // ピルのスタイル適用に必須
    expect(btn.className).toContain('high'); // 60 以上は赤

    // 既定は閉じており、タップで開く
    expect($('#chaos-overlay').hidden).toBe(true);
    btn.click();
    expect($('#chaos-overlay').hidden).toBe(false);
    expect($('#chaos-panel .chaos-desc').textContent).toBe('主な要因はキューバ軍事施設への米軍攻撃。');
    // 要因記事のタイトルは表示しない
    expect($('#chaos-panel .chaos-driver')).toBeNull();
    expect($('#chaos-panel a')).toBeNull();
    expect(btn.getAttribute('aria-expanded')).toBe('true');
    expect(btn.getAttribute('aria-label')).toBe('世界の緊張指数の説明を閉じる');
    expect($('#chaos-panel').getAttribute('role')).toBe('dialog');

    // 再タップで閉じる
    btn.click();
    expect($('#chaos-overlay').hidden).toBe(true);
    expect(btn.getAttribute('aria-expanded')).toBe('false');
    expect(btn.getAttribute('aria-label')).toBe('世界の緊張指数の説明を開く');
  });

  it('ダイアログ以外の場所（オーバーレイ自体）をタップすると閉じる', async () => {
    await bootApp();
    const btn = $('#chaos-btn');
    await vi.waitFor(() => {
      expect(btn.hidden).toBe(false);
    });
    btn.click();
    expect($('#chaos-overlay').hidden).toBe(false);

    // ダイアログ内のクリックでは閉じない（target がオーバーレイでない）
    $('#chaos-panel').click();
    expect($('#chaos-overlay').hidden).toBe(false);
    $('#chaos-panel .chaos-desc').click();
    expect($('#chaos-overlay').hidden).toBe(false);

    // オーバーレイ自体のタップ（ダイアログ外）で閉じる
    $('#chaos-overlay').click();
    expect($('#chaos-overlay').hidden).toBe(true);
    expect(btn.getAttribute('aria-expanded')).toBe('false');
  });

  it('Escape キーでも閉じる', async () => {
    await bootApp();
    const btn = $('#chaos-btn');
    await vi.waitFor(() => {
      expect(btn.hidden).toBe(false);
    });
    btn.click();
    expect($('#chaos-overlay').hidden).toBe(false);

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    expect($('#chaos-overlay').hidden).toBe(true);
  });

  it('未翻訳のときは英語の説明に未翻訳印を付ける', async () => {
    await bootApp({
      chaos: { ...CHAOS, translated: false, description_ja: '' },
    });
    const btn = $('#chaos-btn');
    await vi.waitFor(() => {
      expect(btn.hidden).toBe(false);
    });
    btn.click();
    expect($('#chaos-panel .chaos-desc').textContent).toContain('The main driver');
    expect($('#chaos-panel .untranslated')).toBeTruthy();
  });

  it('サーバーにデータがないときは非表示のまま', async () => {
    await bootApp({ chaos: null });
    await vi.waitFor(() => {
      expect($$('#tabs button').length).toBe(2);
    });
    expect($('#chaos-btn').hidden).toBe(true);
    expect($('#chaos-btn').textContent).toBe('');
  });
});

describe('リグレッションの留め金', () => {
  it('main は touch-action: pan-y を宣言する(無いと実機でスワイプが全滅する)', () => {
    // jsdom の合成イベントはブラウザのジェスチャー奪取を再現しないため、
    // pointer スワイプの前提となるこの宣言の有無を CSS で直接断言する
    const css = readFileSync('internal/kaginews/web/style.css', 'utf8');
    const mainBlock = css.match(/main\s*\{([^}]*)\}/);
    expect(mainBlock).toBeTruthy();
    expect(mainBlock[1]).toMatch(/touch-action:\s*pan-y/);
  });

  it('pointercancel でスワイプ追跡が解除され、後続の move で発動しない', async () => {
    await bootApp();
    const main = $('main');
    const down = new Event('pointerdown');
    Object.assign(down, { pointerType: 'touch', pointerId: 9, clientX: 200, clientY: 100 });
    main.dispatchEvent(down);
    main.dispatchEvent(new Event('pointercancel'));
    // cancel 後に同じ pointerId の move が来ても無視される(ネイティブスクロールに
    // 取られた後の残骸イベントで誤発動しない)
    const move = new Event('pointermove');
    Object.assign(move, { pointerId: 9, clientX: 110, clientY: 100 });
    main.dispatchEvent(move);
    await new Promise((r) => setTimeout(r, 0));
    expect($$('#list li')[0].querySelector('div').textContent).toBe('翻訳見出し');
  });

  it('リグレッションの留め金: ピルは index.html と style.css の契約で成り立つ', () => {
    // かつて index.html 側に class="chaos-btn" が欠落し、ピルの CSS が
    // 一度も効かないまま出荷されていた。実ファイルの両端を断言して再発を防ぐ
    const html = readFileSync('internal/kaginews/web/index.html', 'utf8');
    const tag = html.match(/<button[^>]*id="chaos-btn"[^>]*>/);
    expect(tag).toBeTruthy();
    expect(tag[0]).toMatch(/class="chaos-btn"/);
    const css = readFileSync('internal/kaginews/web/style.css', 'utf8');
    expect(css).toMatch(/\.chaos-btn \{/);
    expect(css).toMatch(/\.chaos-btn\.low/);
    expect(css).toMatch(/\.chaos-btn\.mid/);
    expect(css).toMatch(/\.chaos-btn\.high/);
  });

  it('リグレッションの留め金: ダイアログの説明文は16px、未翻訳印の色は #b25000', () => {
    const css = readFileSync('internal/kaginews/web/style.css', 'utf8');
    const desc = css.match(/#chaos-panel \.chaos-desc \{([^}]*)\}/);
    expect(desc).toBeTruthy();
    expect(desc[1]).toMatch(/font-size:\s*16px/);
    const base = css.match(/(^|\n)\.untranslated \{([^}]*)\}/);
    expect(base).toBeTruthy();
    expect(base[2]).toMatch(/color:\s*#b25000/);
    expect(base[2]).toMatch(/margin-left:\s*6px/);
  });

  it('リグレッションの留め金: index.html の静的参照は SW の SHELL precache と一致する', () => {
    // ?v= によるキー分裂は廃止済み（no-cache 配信 + CACHE バンプ運用）。
    // index.html が参照するパスが SHELL の precache キーと再び食い違うと
    // オフライン直後に CSS 無し画面になるため、文字列一致で固定する
    const html = readFileSync('internal/kaginews/web/index.html', 'utf8');
    const sw = readFileSync('internal/kaginews/web/sw.js', 'utf8');
    expect(html).toMatch(/href="static\/style\.css"/);
    expect(html).not.toMatch(/style\.css\?v=/);
    expect(sw).toContain("'static/style.css'");
    expect(html).toMatch(/src="static\/app\.js"/);
    expect(sw).toContain("'static/app.js'");
    expect(sw).toMatch(/const CACHE = 'kagi-news-v\d+'/);
  });

  it('既読チェックの色は本家と同じ(未読 #cfcfd1、既読 #7BA3FF+縁取り #427AFC)', () => {
    // 本家 news.kagi.com のトグルは未読が primary-200(#cfcfd1)の塗り丸、
    // 既読が fill #7BA3FF / stroke #427AFC。CSS で直接断言して取りこぼさない
    const css = readFileSync('internal/kaginews/web/style.css', 'utf8');
    expect(css).toMatch(/#list \.read-toggle path \{\s*fill:\s*#cfcfd1;\s*stroke:\s*none;\s*\}/);
    expect(css).toMatch(/#list \.read-toggle\.is-read path \{\s*fill:\s*#7BA3FF;\s*stroke:\s*#427AFC;\s*\}/);
  });

  it('既読チェックのSVGは本家と同じ evenodd の丸+チェックパス', () => {
    const js = readFileSync('internal/kaginews/web/app.js', 'utf8');
    expect(js).toContain('fill-rule="evenodd"');
    expect(js).toContain('M10 18a8 8 0 100-16 8 8 0 000 16zm3.707-9.293');
  });
});
