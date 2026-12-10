// 文件：mcp-server-go/core/maintenance_lock_test.go —— RetryMaintenance 锁粒度：逐任务持 updateMu，整轮期间其他写入能插队
// 修改：2026-12-10

package core

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Reisentyann/Mabel-s-Tentacles/mcp-server-go/internal/repo"
)

// slowMetaStore 每次按 uuid 取件慢 3ms（模拟重分析耗时），并在第一次取件时发信号。
type slowMetaStore struct {
	*memStore
	calls   atomic.Int32
	started chan struct{}
	once    sync.Once
}

func (s *slowMetaStore) GetMetadataByUUIDs(ctx context.Context, uuids []string) (map[string]*repo.FileMetadata, error) {
	s.calls.Add(1)
	s.once.Do(func() { close(s.started) })
	time.Sleep(3 * time.Millisecond)
	return s.memStore.GetMetadataByUUIDs(ctx, uuids)
}

// 一轮 20 个任务处理期间，等待 updateMu 的写入方应在整轮结束前拿到锁。
// 等待超过 1ms 后 Go Mutex 进入饥饿模式、下次 Unlock 直接移交，所以结果确定。
func TestRetryMaintenanceReleasesLockBetweenJobs(t *testing.T) {
	ctx := context.Background()
	st := &slowMetaStore{memStore: newMemStore(), started: make(chan struct{})}
	o, err := New(Options{DataDir: t.TempDir(), Store: st, Sink: &memIndex{}})
	if err != nil {
		t.Fatal(err)
	}
	const n = 20
	for i := 0; i < n; i++ {
		id, err := st.PrepareMaintenance(ctx, fmt.Sprintf("missing-%02d", i), "modify", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.FinishMaintenance(ctx, id, "ready", ""); err != nil {
			t.Fatal(err)
		}
	}

	got := make(chan int32, 1)
	go func() {
		<-st.started
		o.updateMu.Lock()
		got <- st.calls.Load()
		o.updateMu.Unlock()
	}()

	if err := o.RetryMaintenance(ctx, n); err != nil {
		t.Fatal(err)
	}
	if at := <-got; at >= n {
		t.Fatalf("写入方在第 %d 个任务后才拿到锁（共 %d 个）：RetryMaintenance 整轮持锁", at, n)
	}
	if st.calls.Load() != n {
		t.Fatalf("处理了 %d 个任务，want %d", st.calls.Load(), n)
	}
}
