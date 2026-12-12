package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestUpdateLockAcrossStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	first, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	run, err := first.StartRun(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(run.release)
	defer release()
	second, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := second.StartRun(time.Time{}); !errors.Is(err, errUpdating) {
		t.Fatalf("另一個程序不應取得更新鎖：%v", err)
	}
	app := &App{st: second}
	req := httptest.NewRequest(http.MethodPost, "/api/update", nil)
	req.Header.Set("X-Twyield", "1")
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("更新中收到 HTTP %d", rec.Code)
	}
	last, err := second.LastRun(false)
	if err != nil || last == nil || last.ID != run.id || last.Status != "running" {
		t.Fatalf("進行中的更新被取代：%+v，%v", last, err)
	}

	// 模擬第一個程序中斷，釋放鎖但沒有寫入結束紀錄。
	release()
	next, err := second.StartRun(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	defer next.release()
	var status string
	if err := second.db.QueryRow(`SELECT status FROM run WHERE id = ?`, run.id).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("中斷的更新未清理：%s，%v", status, err)
	}
}

func TestUpdateRetryWindow(t *testing.T) {
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	slot := time.Date(2026, 12, 12, 18, 30, 0, 0, taipei)
	check := func(want time.Time) {
		t.Helper()
		got, err := st.nextUpdate(slot)
		if err != nil || !got.Equal(want) {
			t.Fatalf("下次更新 = %v，預期 %v，%v", got, want, err)
		}
	}
	check(slot)
	for i := 0; i < 13; i++ {
		at := slot.Add(time.Duration(i) * 30 * time.Minute)
		status := "failed"
		if i == 0 {
			status = "partial"
		}
		if _, err := st.db.Exec(`INSERT INTO run (started, finished, status) VALUES (?, ?, ?)`, stampAt(at), stampAt(at), status); err != nil {
			t.Fatal(err)
		}
		if i < 12 {
			check(at.Add(30 * time.Minute))
		}
	}
	check(slot.AddDate(0, 0, 1))
	slot = slot.AddDate(0, 0, 1)
	check(slot)
}
