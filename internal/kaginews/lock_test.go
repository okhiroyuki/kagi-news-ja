package kaginews

import (
	"path/filepath"
	"testing"
)

func TestRefreshLockIsExclusive(t *testing.T) {
	cfg := &Config{DBPath: filepath.Join(t.TempDir(), "test.db")} // 絶対パスなので exe 基準の解決は動かない
	release, err := refreshLock(cfg)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	// 保持中は 2 つ目の取得が失敗する
	if _, err := refreshLock(cfg); err == nil {
		t.Error("second lock should fail while the first is held")
	}
	release()
	// 解放後は再取得できる
	release2, err := refreshLock(cfg)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	release2()
}
