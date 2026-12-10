// 文件：manager-go/updater_superseded_test.go —— T2/T3 锁内 checksum 复核：分析期间有更新写入时放弃旧结果
// 修改：2026-12-10

package manager_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Reisentyann/Mabel-s-Tentacles/manager-go"
)

// 分析在锁外完成后、进锁前，别的写路径提交了新 checksum：旧结果不得覆盖。
func TestAnalyzeSupersededByConcurrentWrite(t *testing.T) {
	ctx := context.Background()
	m, st, sink, _ := newTestManager(t)
	intakeFile(t, m, "note.txt", "hello")
	beforeUps := st.ups["note.txt"]
	beforeFeeds := len(sink.feeds)

	m.SetMetaUpdateRunner(func(fn func() error) error {
		// 模拟 T1 在分析期间写入了新内容
		st.rows["note.txt"].Checksum = "newer-checksum"
		st.rows["note.txt"].Attributes = []byte(`{"llm-title":"新"}`)
		return fn()
	})

	_, err := m.AnalyzeFile(ctx, "note.txt")
	if !errors.Is(err, manager.ErrSuperseded) {
		t.Fatalf("err = %v, want ErrSuperseded", err)
	}
	if got := st.rows["note.txt"].Checksum; got != "newer-checksum" {
		t.Fatalf("新 checksum 被覆盖为 %q", got)
	}
	if string(st.rows["note.txt"].Attributes) != `{"llm-title":"新"}` {
		t.Fatalf("新属性被覆盖: %s", st.rows["note.txt"].Attributes)
	}
	if st.ups["note.txt"].Checksum != beforeUps.Checksum {
		t.Fatal("不应发生新的 UpsertMeta")
	}
	if len(sink.feeds) != beforeFeeds {
		t.Fatalf("不应喂索引: feeds %d → %d", beforeFeeds, len(sink.feeds))
	}
}

// 锁内看到的 checksum 已经等于本次算出的值（别人写的是同一内容）：照常写回。
func TestAnalyzeNotSupersededWhenSameContent(t *testing.T) {
	ctx := context.Background()
	m, st, sink, _ := newTestManager(t)
	intakeFile(t, m, "same.txt", "hello")
	beforeFeeds := len(sink.feeds)
	m.SetMetaUpdateRunner(func(fn func() error) error { return fn() })

	if _, err := m.AnalyzeFile(ctx, "same.txt"); err != nil {
		t.Fatalf("AnalyzeFile: %v", err)
	}
	if len(sink.feeds) != beforeFeeds+1 {
		t.Fatalf("应喂索引一次: feeds %d → %d", beforeFeeds, len(sink.feeds))
	}
	if _, ok := upsertedAttrs(t, st, "same.txt")["cod-basic-ver"]; !ok {
		t.Fatal("未写入 cod 字段")
	}
}
