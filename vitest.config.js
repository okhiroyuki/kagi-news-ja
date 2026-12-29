import { defineConfig } from 'vitest/config';

export default defineConfig({
  test: {
    // internal/kaginews/web/app.js はクラシックスクリプトで go:embed の対象。テストファイルは
    // internal/kaginews/web/ の外に置き、jsdom 上で DOM ごと読み込んで黒盒的に検証する
    environment: 'jsdom',
    include: ['tests/**/*.test.js'],
  },
});
