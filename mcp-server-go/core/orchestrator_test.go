// 文件：mcp-server-go/core/orchestrator_test.go —— 编排机骨架测试：执行器管线 / 队列生命周期 / Describe 闸门 / 检索降级 / 索引重建
// 修改：2026-10-14（日期由 fresh-header.ps1 刷新）

package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
	"github.com/Reisentyann/Mabel-s-Tentacles/indexer-go"
	"github.com/Reisentyann/Mabel-s-Tentacles/manager-go"
	"github.com/Reisentyann/Mabel-s-Tentacles/mcp-server-go/internal/repo"
	"github.com/Reisentyann/Mabel-s-Tentacles/mcp-server-go/internal/search"
	"github.com/Reisentyann/Mabel-s-Tentacles/mcp-server-go/internal/service"
)

// —— 测试替身 ——

// memStore Store 最小面的内存实现（近似 COALESCE 语义：指针 nil 不覆盖）。
type memStore struct {
	mu        sync.Mutex
	rows      map[string]*repo.FileMetadata
	names     map[string]string
	ups       int // Upsert 次数（KindMove 零触发断言用）
	jobs      map[int64]repo.MaintenanceJob
	jobStates map[int64]string
	nextJob   int64
}

func newMemStore() *memStore {
	return &memStore{rows: map[string]*repo.FileMetadata{}, names: map[string]string{}, jobs: map[int64]repo.MaintenanceJob{}, jobStates: map[int64]string{}}
}

func (s *memStore) PrepareMaintenance(_ context.Context, uuid, kind, session, user string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextJob++
	id := s.nextJob
	s.jobs[id] = repo.MaintenanceJob{ID: id, UUID: uuid, Kind: kind, Session: session, User: user}
	s.jobStates[id] = "prepared"
	return id, nil
}
func (s *memStore) FinishMaintenance(_ context.Context, id int64, status, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.jobs[id]
	if status == "retry" {
		j.Attempts++
	}
	if status == "done" || status == "cancelled" {
		delete(s.jobs, id)
		delete(s.jobStates, id)
	} else {
		s.jobs[id] = j
		s.jobStates[id] = status
	}
	return nil
}
func (s *memStore) PendingMaintenance(_ context.Context, limit int) ([]repo.MaintenanceJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []repo.MaintenanceJob{}
	for _, j := range s.jobs {
		if s.jobStates[j.ID] != "ready" && s.jobStates[j.ID] != "retry" {
			continue
		}
		s.jobStates[j.ID] = "processing"
		out = append(out, j)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
func (s *memStore) RecoverMaintenanceClaims(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, state := range s.jobStates {
		if state == "processing" || state == "prepared" {
			s.jobStates[id] = "ready"
		}
	}
	return nil
}

func (s *memStore) AnalysisName(_ context.Context, uuid string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p, row := range s.rows {
		if row.UUID == uuid {
			if name := s.names[p]; name != "" {
				return name, nil
			}
			return p, nil
		}
	}
	return "", nil
}
func (s *memStore) IsIntakePending(context.Context, string) (bool, error) { return false, nil }

// upserts 累计 Upsert 次数（KindMove 早退断言：move 不得触发重分析落库）。
func (s *memStore) upserts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ups
}

// rename 模拟管理机 Move 后的行形态（测试基建）：键迁移 + moved_from
// 记谱系，uuid / 归属 / 描述全不动——repo.MoveMetadata 的内存镜像。
func (s *memStore) rename(t *testing.T, from, to string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.rows[from]
	if !ok {
		t.Fatalf("rename: no row for %q", from)
	}
	delete(s.rows, from)
	m.FilePath = to
	m.MovedFrom = &from
	s.rows[to] = m
}

func (s *memStore) GetMetadata(_ context.Context, p string) (*repo.FileMetadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.rows[p]; ok {
		cp := *m
		return &cp, nil
	}
	return nil, pgx.ErrNoRows // 与 repo 同口径：无行返回 ErrNoRows
}

func (s *memStore) UpsertMetadata(_ context.Context, m *repo.FileMetadata) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ups++
	if old, ok := s.rows[m.FilePath]; ok {
		if m.Title != nil {
			old.Title = m.Title
		}
		if m.Description != nil {
			old.Description = m.Description
		}
		if m.Tags != nil {
			old.Tags = m.Tags
		}
		if m.FileType != nil {
			old.FileType = m.FileType
		}
		if m.MimeType != nil {
			old.MimeType = m.MimeType
		}
		if m.Extension != nil {
			old.Extension = m.Extension
		}
		if m.SizeBytes != nil {
			old.SizeBytes = m.SizeBytes
		}
		if m.Checksum != nil {
			old.Checksum = m.Checksum
		}
		if m.SessionID != nil {
			old.SessionID = m.SessionID
		}
		if len(m.Attributes) > 0 {
			old.Attributes = m.Attributes
		}
		if m.Scope != "" {
			old.Scope = m.Scope
		}
		return old.UUID, nil
	}
	cp := *m
	cp.UUID = "uuid-" + m.FilePath
	if cp.Scope == "" {
		cp.Scope = "global"
	}
	s.rows[m.FilePath] = &cp
	return cp.UUID, nil
}

func (s *memStore) ListMetadataPage(_ context.Context, since string, limit int) ([]repo.FileMetadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var paths []string
	for p := range s.rows {
		if p > since {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	if len(paths) > limit {
		paths = paths[:limit]
	}
	out := make([]repo.FileMetadata, 0, len(paths))
	for _, p := range paths {
		out = append(out, *s.rows[p])
	}
	return out, nil
}

// GetMetadataByUUIDs 批量凭 uuid 取件（索引路径测试的支撑）：遍历行找
// uuid 匹配，缺失不入 map（与 repo 口径一致）。
func (s *memStore) GetMetadataByUUIDs(_ context.Context, uuids []string) (map[string]*repo.FileMetadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := map[string]bool{}
	for _, u := range uuids {
		want[u] = true
	}
	out := make(map[string]*repo.FileMetadata, len(uuids))
	for _, m := range s.rows {
		if want[m.UUID] {
			cp := *m
			out[m.UUID] = &cp
		}
	}
	return out, nil
}

func (s *memStore) SoftDeleteMetadata(_ context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.rows[path]
	if !ok {
		return errors.New("no row")
	}
	m.IsDeleted = true
	return nil
}

func (s *memStore) row(t *testing.T, p string) *repo.FileMetadata {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.rows[p]; ok {
		return m
	}
	t.Fatalf("no row for %s", p)
	return nil
}

// fakeSink 记录型喂食替身。
type sinkFeed struct {
	uuid     string
	old, new map[string]any
}

type fakeSink struct {
	mu    sync.Mutex
	feeds []sinkFeed
}

func (s *fakeSink) Update(uuid string, old, new map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.feeds = append(s.feeds, sinkFeed{uuid: uuid, old: old, new: new})
}

func (s *fakeSink) snapshot() []sinkFeed {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sinkFeed(nil), s.feeds...)
}

// stubSearcher SQL 兜底替身（计调用次数）。
type stubSearcher struct {
	mu    sync.Mutex
	calls int
}

func (s *stubSearcher) Search(_ context.Context, _ search.Query) ([]repo.FileMetadata, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return nil, 0, nil
}

func (s *stubSearcher) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// memIndex IndexSource 替身（记录重建载荷；Query 可编程返回预设 uuid 集）。
type memIndex struct {
	mu       sync.Mutex
	rebuilt  map[string]map[string]any
	rebuilds int
	hits     []string // Query 的预设返回（nil = 空集）
	expr     indexer.Expr
	queries  int
	catalog  []indexer.FieldInfo // Catalog 的预设返回
}

func (m *memIndex) Query(expr indexer.Expr) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expr = expr
	m.queries++
	return m.hits, nil
}

func (m *memIndex) Update(uuid string, old, next map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rebuilt == nil {
		m.rebuilt = map[string]map[string]any{}
	}
	if len(next) == 0 {
		delete(m.rebuilt, uuid)
		return
	}
	cp := map[string]any{}
	for k, v := range next {
		cp[k] = v
	}
	m.rebuilt[uuid] = cp
}

func (m *memIndex) Catalog() []indexer.FieldInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.catalog
}

func (m *memIndex) Rebuild(all map[string]map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rebuilt = all
	m.rebuilds++
	return nil
}

func (m *memIndex) snapshot() (map[string]map[string]any, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rebuilt, m.rebuilds
}

func ptr[T any](v T) *T { return &v }

// waitFor 轮询等待条件成立（异步测试的会合点）。
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout waiting for condition")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func mustWrite(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// intakeSeed 模拟入库时序（2026-09-08 物理随机化）：占位行先行拿 uuid
// → uuid 派生物理路径落盘——工具层经管理机 Reserve+Write 保证的形态。
func intakeSeed(t *testing.T, ms *memStore, dir, logic, content string) string {
	t.Helper()
	uuid, err := ms.UpsertMetadata(context.Background(), &repo.FileMetadata{FilePath: logic})
	if err != nil {
		t.Fatal(err)
	}
	rel, serr := manager.StoragePathOf(uuid, logic)
	if serr != nil {
		t.Fatal(serr)
	}
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, dir, filepath.FromSlash(rel), content)
	return uuid
}

// —— 用例 ——

func TestNewValidation(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected error for empty options")
	}
	if _, err := New(Options{DataDir: "x"}); err == nil {
		t.Fatal("expected error for nil store")
	}
}

// TestExecuteMoveEarlyExit KindMove 早退（文件管理域 2026-09-08）：键已由
// 管理机改好——执行器零盘读、零 Upsert、零喂索引（Move = 纯 DB 键改，
// 统一描述管线不触发）。
func TestExecuteMoveEarlyExit(t *testing.T) {
	dir := t.TempDir()
	ms := newMemStore()
	uuid := intakeSeed(t, ms, dir, "旧.txt", "# 内容\n\n正文不变。\n")
	// 模拟管理机 Move 后的行形态：键已迁、uuid 不变
	ms.rename(t, "旧.txt", "新.txt")

	sn := &fakeSink{}
	o, err := New(Options{DataDir: dir, Store: ms, Sink: sn})
	if err != nil {
		t.Fatal(err)
	}
	feedsBefore := len(sn.snapshot())
	upsBefore := ms.upserts()

	rep, err := o.execute(context.Background(), Event{Kind: KindMove, Path: "新.txt", SessionID: "s-move"})
	if err != nil {
		t.Fatal(err)
	}
	if rep == nil {
		t.Fatal("move report nil")
	}
	// 零触发三连：无新喂食 / 无新 Upsert / 盘未动（描述事实不变）
	if got := len(sn.snapshot()); got != feedsBefore {
		t.Fatalf("sink feeds = %d, want %d (move must not feed index)", got, feedsBefore)
	}
	if got := ms.upserts(); got != upsBefore {
		t.Fatalf("upserts = %d, want %d (move must not re-analyze)", got, upsBefore)
	}
	_ = uuid
}

func TestExecutePipeline(t *testing.T) {
	dir := t.TempDir()
	content := "# 深夜书架\n\n第一章 来电\n\n梅贝尔整理着书架上的旧书。\n"

	ms := newMemStore()
	intakeSeed(t, ms, dir, "note.txt", content)
	ms.row(t, "note.txt").Tags = []string{"人工标签"}
	ms.row(t, "note.txt").Attributes = describer.JSONFromAttrs(map[string]any{
		"sp-cod-jm-old": "stale",
	})
	sn := &fakeSink{}
	o, err := New(Options{DataDir: dir, Store: ms, Sink: sn})
	if err != nil {
		t.Fatal(err)
	}

	rep, err := o.execute(context.Background(), Event{
		Kind: KindWrite, Path: "note.txt", SessionID: "s1",
		Agent: &AgentMeta{Title: ptr("书架笔记"), Tags: []string{"jm-tag"}, Attributes: map[string]any{
			"sp-cod-jm-demo": "kept",
			"sp-cod-jm-tags": []string{"jm-tag"},
			"sp-src-demo":    "ignored",
			"cod-forbidden":  "ignored",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.UUID == "" {
		t.Fatal("uuid empty")
	}
	fams := strings.Join(rep.Families, ",")
	if !strings.Contains(fams, "basic") || !strings.Contains(fams, "text") {
		t.Fatalf("families missing basic/text: %v", rep.Families)
	}
	if rep.CodKeys == 0 {
		t.Fatal("no cod keys produced")
	}

	row := ms.row(t, "note.txt")
	attrs := describer.AttrsFromJSON(row.Attributes)
	if attrs["cod-text-language"] != "zh" {
		t.Fatalf("cod-text-language = %v, want zh", attrs["cod-text-language"])
	}
	if row.Title == nil || *row.Title != "书架笔记" {
		t.Fatalf("agent title not persisted: %v", row.Title)
	}
	if row.Checksum == nil || *row.Checksum != service.ChecksumSHA256([]byte(content)) {
		t.Fatal("checksum mismatch with content hash")
	}
	if row.SessionID == nil || *row.SessionID != "s1" {
		t.Fatalf("session not persisted: %v", row.SessionID)
	}
	attrs = describer.AttrsFromJSON(row.Attributes)
	if attrs["sp-cod-jm-demo"] != "kept" {
		t.Fatalf("source attribute not persisted: %#v", attrs)
	}
	if _, ok := attrs["sp-cod-jm-old"]; ok {
		t.Fatal("stale JM source attribute must be purged on a fresh source snapshot")
	}
	if _, ok := attrs["sp-src-demo"]; ok {
		t.Fatal("source adapter must use sp-cod-jm-* attributes")
	}
	if _, ok := attrs["cod-forbidden"]; ok {
		t.Fatal("source adapter must not inject cod-* attributes")
	}
	if got := ms.row(t, "note.txt").Tags; len(got) != 2 || got[0] != "人工标签" || got[1] != "jm-tag" {
		t.Fatalf("source tags = %#v", got)
	}

	feeds := sn.snapshot()
	if len(feeds) != 1 {
		t.Fatalf("sink feeds = %d, want 1", len(feeds))
	}
	if feeds[0].uuid != rep.UUID {
		t.Fatalf("feed uuid %q != %q", feeds[0].uuid, rep.UUID)
	}
	if feeds[0].new == nil || feeds[0].new["cod-text-language"] != "zh" {
		t.Fatal("feed new attrs missing cod-text-language")
	}
}

func TestExecuteUsesDirectoryDisplayNameAndPreservesVisibility(t *testing.T) {
	dir := t.TempDir()
	ms := newMemStore()
	intakeSeed(t, ms, dir, "opaque-key", "A short plain text document.")
	ms.names["opaque-key"] = "report.txt"
	ms.row(t, "opaque-key").Visibility = "private"
	o, err := New(Options{DataDir: dir, Store: ms})
	if err != nil {
		t.Fatal(err)
	}
	report, err := o.execute(context.Background(), Event{Kind: KindWrite, Path: "opaque-key"})
	if err != nil {
		t.Fatal(err)
	}
	row := ms.row(t, "opaque-key")
	if row.Visibility != "private" {
		t.Fatalf("visibility=%q", row.Visibility)
	}
	if row.Extension == nil || *row.Extension != ".txt" {
		t.Fatalf("extension=%v", row.Extension)
	}
	if !strings.Contains(strings.Join(report.Families, ","), "text") {
		t.Fatalf("display-name routing families=%v", report.Families)
	}
}

func TestExecuteMissingFile(t *testing.T) {
	dir := t.TempDir()
	ms := newMemStore()
	o, err := New(Options{DataDir: dir, Store: ms})
	if err != nil {
		t.Fatal(err)
	}
	// 容灾路径：占位行在、盘上竞态消失 → stat 失败返回错误（调用方丢弃，
	// T2 兜底），不 panic
	if _, err := ms.UpsertMetadata(context.Background(), &repo.FileMetadata{FilePath: "ghost.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.execute(context.Background(), Event{Kind: KindWrite, Path: "ghost.txt"}); err == nil {
		t.Fatal("expected error for missing file")
	}
	// 无占位行（未入库）：同样失败（intake first）
	if _, err := o.execute(context.Background(), Event{Kind: KindWrite, Path: "no-row.txt"}); err == nil {
		t.Fatal("expected error for missing reserve row")
	}
}

func TestQueueLifecycle(t *testing.T) {
	dir := t.TempDir()

	ms := newMemStore()
	intakeSeed(t, ms, dir, "q.txt", "hello world\n")
	sn := &fakeSink{}
	o, err := New(Options{DataDir: dir, Store: ms, Sink: sn})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.Start(ctx)

	if !o.Submit(Event{Kind: KindWrite, Path: "q.txt", SessionID: "s1"}) {
		t.Fatal("submit rejected")
	}
	waitFor(t, func() bool { return o.Stats().Processed >= 1 })

	st := o.Stats()
	if st.Submitted != 1 || st.Dropped != 0 || st.InFlight != 0 {
		t.Fatalf("stats = %+v", st)
	}
	if len(sn.snapshot()) != 1 {
		t.Fatal("sink not fed by worker")
	}

	o.Stop()
	if o.Submit(Event{Kind: KindWrite, Path: "q.txt"}) {
		t.Fatal("submit after stop should be rejected")
	}
}

func TestSubmitOverflow(t *testing.T) {
	o, err := New(Options{DataDir: "x", Store: newMemStore(), QueueCap: 1})
	if err != nil {
		t.Fatal(err)
	}
	// 不 Start：事件滞留队列占满容量，第二个事件按容灾立场丢弃
	if !o.Submit(Event{Kind: KindWrite, Path: "a"}) {
		t.Fatal("first submit should succeed")
	}
	if o.Submit(Event{Kind: KindWrite, Path: "b"}) {
		t.Fatal("second submit should be dropped")
	}
	if o.Stats().Dropped != 1 {
		t.Fatalf("dropped = %d, want 1", o.Stats().Dropped)
	}
}

func TestDescribeGateAndTombstone(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "d.txt", "你好世界\n")

	ms := newMemStore()
	sn := &fakeSink{}
	o, err := New(Options{DataDir: dir, Store: ms, Sink: sn})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// describe 前置行（行是存在性事实源：describe 不创建行——无行 404；
	// 归属打标由 write 路径承担）
	if _, err := ms.UpsertMetadata(ctx, &repo.FileMetadata{FilePath: "d.txt"}); err != nil {
		t.Fatal(err)
	}

	// 第一轮：cod 越权 + 词表外被拒；合法 sp-llm 落库
	res, err := o.Describe(ctx, DescribeRequest{
		Path:        "d.txt",
		Description: ptr("初稿"),
		Attributes: map[string]any{
			"cod-image-width":   999,
			"llm-semantic-type": "科幻小说",
			"sp-llm-观察":         "有趣",
		},
	}, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rejected) != 2 {
		t.Fatalf("rejected = %v, want 2 entries", res.Rejected)
	}
	row := ms.row(t, "d.txt")
	attrs := describer.AttrsFromJSON(row.Attributes)
	if attrs["sp-llm-观察"] != "有趣" {
		t.Fatalf("sp-llm-观察 = %v, want 有趣", attrs["sp-llm-观察"])
	}
	if _, ok := attrs["cod-image-width"]; ok {
		t.Fatal("cod-image-width should be rejected (cod 区只读)")
	}
	if attrs["llm-source"] != "agent" {
		t.Fatalf("llm-source = %v, want agent", attrs["llm-source"])
	}
	if row.Description == nil || *row.Description != "初稿" {
		t.Fatalf("description = %v, want 初稿", row.Description)
	}
	if len(sn.snapshot()) != 1 {
		t.Fatal("describe should feed sink")
	}

	// 第二轮：null 墓碑删除 sp 键
	if _, err := o.Describe(ctx, DescribeRequest{
		Path:       "d.txt",
		Attributes: map[string]any{"sp-llm-观察": nil},
	}, "sess-2"); err != nil {
		t.Fatal(err)
	}
	attrs = describer.AttrsFromJSON(ms.row(t, "d.txt").Attributes)
	if _, ok := attrs["sp-llm-观察"]; ok {
		t.Fatal("sp-llm-观察 should be tombstoned")
	}

	// 第三轮：append 模式拼段
	if _, err := o.Describe(ctx, DescribeRequest{
		Path:        "d.txt",
		Description: ptr("补记"),
		Mode:        "append",
	}, "sess-3"); err != nil {
		t.Fatal(err)
	}
	if d := ms.row(t, "d.txt").Description; d == nil || *d != "初稿\n\n补记" {
		t.Fatalf("append description = %v, want 初稿\\n\\n补记", d)
	}
}

func TestSearchDegradation(t *testing.T) {
	ctx := context.Background()

	fb := &stubSearcher{}
	o, err := New(Options{DataDir: "x", Store: newMemStore(), Fallback: fb})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.Search(ctx, search.Query{Text: "q"}); err != nil {
		t.Fatal(err)
	}
	if fb.count() != 1 {
		t.Fatalf("fallback calls = %d, want 1", fb.count())
	}

	// 无兜底也无索引 → 明确报错（不静默空结果）
	o2, err := New(Options{DataDir: "x", Store: newMemStore()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := o2.Search(ctx, search.Query{}); err == nil {
		t.Fatal("expected error without fallback")
	}
}

// TestSearchIndexed 索引优先路径（检索索引化 2026-09-06）：
// 属性过滤 → Index.Query → uuid 批量取件 → 内存复判（可见性/软删）
// → updated_at DESC 排序分页；fallback 全程不被调（未降级）。
func TestSearchIndexed(t *testing.T) {
	ctx := context.Background()
	ms := newMemStore()
	for _, p := range []string{"hit-new.txt", "hit-old.txt", "priv.txt", "gone.txt"} {
		if _, err := ms.UpsertMetadata(ctx, &repo.FileMetadata{
			FilePath: p, Visibility: "public", FileType: ptr("text"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 私文件（bob 不可见）与软删行（索引路径恒排除）
	ms.rows["priv.txt"].Visibility = "private"
	ms.rows["priv.txt"].OwnerID = ptr("alice")
	ms.rows["gone.txt"].IsDeleted = true
	// 排序口径：hit-new 比 hit-old 新
	ms.rows["hit-old.txt"].UpdatedAt = time.Now().Add(-time.Hour)
	ms.rows["hit-new.txt"].UpdatedAt = time.Now()

	idx := &memIndex{hits: []string{"uuid-hit-new.txt", "uuid-hit-old.txt", "uuid-priv.txt", "uuid-gone.txt"}}
	fb := &stubSearcher{}
	o, err := New(Options{DataDir: "x", Store: ms, Index: idx, Fallback: fb})
	if err != nil {
		t.Fatal(err)
	}

	items, total, err := o.Search(ctx, search.Query{
		Attributes: map[string]any{"cod-text-lines": 3},
		ViewerName: "bob", // 非 admin：只见 public
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("total=%d len=%d, want 2/2（priv 不可见、gone 软删排除）", total, len(items))
	}
	if items[0].FilePath != "hit-new.txt" || items[1].FilePath != "hit-old.txt" {
		t.Fatalf("order = [%s, %s], want updated_at DESC", items[0].FilePath, items[1].FilePath)
	}
	if fb.count() != 0 {
		t.Fatalf("fallback calls = %d, want 0（索引路径不降级）", fb.count())
	}
	// 条件映射：标量 → eq
	leaves, ok := idx.expr.Leaves()
	if !ok || len(leaves) != 1 || leaves[0].Field != "cod-text-lines" || leaves[0].Op != indexer.OpEq {
		t.Fatalf("expr = %+v, want eq cod-text-lines", leaves)
	}

	// 分页：page=2 size=1（同观察者口径）→ 只剩 hit-old
	items, total, err = o.Search(ctx, search.Query{
		Attributes: map[string]any{"k": "v"}, Page: 2, Size: 1, ViewerName: "bob",
	})
	if err != nil || total != 2 || len(items) != 1 || items[0].FilePath != "hit-old.txt" {
		t.Fatalf("paged = (%d items, total %d, err %v)", len(items), total, err)
	}
}

// TestSearchIndexedEmptyLegal 索引空集 = 合法答案（无命中）：返回空结果，
// 不降级 SQL。
func TestSearchIndexedEmptyLegal(t *testing.T) {
	ctx := context.Background()
	idx := &memIndex{} // hits=nil → Query 返回空集
	fb := &stubSearcher{}
	o, err := New(Options{DataDir: "x", Store: newMemStore(), Index: idx, Fallback: fb})
	if err != nil {
		t.Fatal(err)
	}
	items, total, err := o.Search(ctx, search.Query{Attributes: map[string]any{"k": "v"}})
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("empty-legal = (%d items, total %d, err %v), want 0/0/nil", len(items), total, err)
	}
	if fb.count() != 0 {
		t.Fatalf("fallback calls = %d, want 0（空集不降级）", fb.count())
	}
}

// TestSearchIndexedDegrade 降级判定：属性为空 / 文本关键词 / 含软删 /
// 索引未装配——四种场景均走 SQL 兜底。
func TestSearchIndexedDegrade(t *testing.T) {
	ctx := context.Background()
	ms := newMemStore()
	idx := &memIndex{hits: []string{"uuid-x.txt"}}
	fb := &stubSearcher{}
	o, err := New(Options{DataDir: "x", Store: ms, Index: idx, Fallback: fb})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []search.Query{
		{}, // 无属性过滤（索引无价值场景）
		{Text: "kw", Attributes: map[string]any{"k": "v"}},           // 文本走 SQL LIKE
		{Attributes: map[string]any{"k": "v"}, IncludeDeleted: true}, // 软删全集口径
	} {
		if _, _, err := o.Search(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if fb.count() != 3 {
		t.Fatalf("fallback calls = %d, want 3", fb.count())
	}
	if idx.queries != 0 {
		t.Fatalf("index queries = %d, want 0（全部降级，不该问索引）", idx.queries)
	}
}

// TestSearchByConditions 条件数组直查（search_files 工具入口，目录批次
// 2026-09-09）：显式条件原样进索引（And）→ 取件复判分页；空条件不问索引；
// 降级口径：eq/in 折回 Attributes 走 SQL，gt/lt/range 索引不可用时报错。
func TestSearchByConditions(t *testing.T) {
	ctx := context.Background()
	ms := newMemStore()
	for _, p := range []string{"hit-new.txt", "hit-old.txt", "priv.txt"} {
		if _, err := ms.UpsertMetadata(ctx, &repo.FileMetadata{
			FilePath: p, Visibility: "public", FileType: ptr("text"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	ms.rows["priv.txt"].Visibility = "private"
	ms.rows["priv.txt"].OwnerID = ptr("alice")
	ms.rows["hit-old.txt"].UpdatedAt = time.Now().Add(-time.Hour)
	ms.rows["hit-new.txt"].UpdatedAt = time.Now()

	idx := &memIndex{hits: []string{"uuid-hit-new.txt", "uuid-hit-old.txt", "uuid-priv.txt"}}
	fb := &stubSearcher{}
	o, err := New(Options{DataDir: "x", Store: ms, Index: idx, Fallback: fb})
	if err != nil {
		t.Fatal(err)
	}

	// 显式条件（eq + range，And 交集）原样进索引
	expr := indexer.And(
		indexer.Leaf("cod-text-language", indexer.OpEq, "zh"),
		indexer.Leaf("cod-text-lines", indexer.OpRange, [2]any{1, 99}),
	)
	items, total, err := o.SearchByConditions(ctx, expr, search.Query{ViewerName: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 || items[0].FilePath != "hit-new.txt" {
		t.Fatalf("by-conditions = %d items, total %d（priv 应被复判剔除）", len(items), total)
	}
	leaves, _ := idx.expr.Leaves()
	if len(leaves) != 2 || leaves[1].Op != indexer.OpRange {
		t.Fatalf("expr 原样传递失败: %+v", leaves)
	}
	if fb.count() != 0 {
		t.Fatalf("fallback calls = %d, want 0", fb.count())
	}

	// 空条件：空集直返，不问索引不降级
	idx.queries = 0
	if items, total, err = o.SearchByConditions(ctx, indexer.Expr{}, search.Query{}); err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("empty expr = (%d items, %d, err %v), want 0/0/nil", len(items), total, err)
	}
	if idx.queries != 0 || fb.count() != 0 {
		t.Fatal("空条件不该问索引/兜底")
	}

	// 索引空集：合法答案，不降级
	idx.hits = nil
	if _, total, err = o.SearchByConditions(ctx, expr, search.Query{}); err != nil || total != 0 {
		t.Fatalf("index empty = (total %d, err %v), want 0/nil", total, err)
	}
	if fb.count() != 0 {
		t.Fatal("索引空集不该降级")
	}

	// 降级：索引未装配 + 纯 And eq/in → 折回 Attributes 走 SQL
	oNoIdx, err := New(Options{DataDir: "x", Store: newMemStore(), Fallback: fb})
	if err != nil {
		t.Fatal(err)
	}
	eqExpr := indexer.Leaf("k", indexer.OpEq, "v")
	if _, _, err = oNoIdx.SearchByConditions(ctx, eqExpr, search.Query{}); err != nil {
		t.Fatal(err)
	}
	if fb.count() != 1 {
		t.Fatalf("eq 降级后 fallback calls = %d, want 1", fb.count())
	}

	// 降级折不动：索引未装配 + range → 报错（宁缺毋滥不静默错答）
	rngExpr := indexer.Leaf("k", indexer.OpRange, [2]any{1, 2})
	if _, _, err = oNoIdx.SearchByConditions(ctx, rngExpr, search.Query{}); err == nil {
		t.Fatal("range + 无索引应报错")
	}

	// 降级折不动：索引未装配 + or/not → 报错（布尔组合是索引专长，@> 装不下）
	orExpr := indexer.Or(indexer.Leaf("k", indexer.OpEq, "v"), indexer.Leaf("k2", indexer.OpEq, "v2"))
	if _, _, err = oNoIdx.SearchByConditions(ctx, orExpr, search.Query{}); err == nil {
		t.Fatal("or + 无索引应报错")
	}
	notExpr := indexer.Not(indexer.Leaf("k", indexer.OpEq, "v"))
	if _, _, err = oNoIdx.SearchByConditions(ctx, notExpr, search.Query{}); err == nil {
		t.Fatal("not + 无索引应报错")
	}
}

// TestSearchByConditionsOrderBy 属性排序（检索语言扩展 2026-09-10）：
// OrderBy 命中集按该值排（desc 大者在前 / asc 小者在前），缺键行恒排
// 末尾（「最大」不可能是缺值的行）；size=1 + desc = 取最大文件。
func TestSearchByConditionsOrderBy(t *testing.T) {
	ctx := context.Background()
	ms := newMemStore()
	rows := []struct {
		path  string
		lines any // nil = 缺键
	}{
		{"a.txt", 10},
		{"b.txt", 420},
		{"c.txt", 88},
		{"d.txt", nil}, // 缺 cod-text-lines（该文件从未适用 text 家族）
	}
	for _, r := range rows {
		attrs := map[string]any{"cod-text-language": "zh"}
		if r.lines != nil {
			attrs["cod-text-lines"] = r.lines
		}
		if _, err := ms.UpsertMetadata(ctx, &repo.FileMetadata{
			FilePath: r.path, Visibility: "public",
			Attributes: describer.JSONFromAttrs(attrs),
		}); err != nil {
			t.Fatal(err)
		}
	}
	idx := &memIndex{hits: []string{"uuid-a.txt", "uuid-b.txt", "uuid-c.txt", "uuid-d.txt"}}
	o, err := New(Options{DataDir: "x", Store: ms, Index: idx, Fallback: &stubSearcher{}})
	if err != nil {
		t.Fatal(err)
	}
	expr := indexer.Leaf("cod-text-language", indexer.OpEq, "zh")

	// desc：420 → 88 → 10 → 缺键垫底
	items, _, err := o.SearchByConditions(ctx, expr, search.Query{OrderBy: "cod-text-lines"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pathsOf(items); got != "b.txt,c.txt,a.txt,d.txt" {
		t.Fatalf("desc order = %s, want b,c,a,d(缺键最后)", got)
	}

	// asc：10 → 88 → 420 → 缺键垫底
	items, _, err = o.SearchByConditions(ctx, expr, search.Query{OrderBy: "cod-text-lines", Order: "asc"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pathsOf(items); got != "a.txt,c.txt,b.txt,d.txt" {
		t.Fatalf("asc order = %s, want a,c,b,d(缺键最后)", got)
	}

	// size=1 + desc = 最大文件（二分法退役）
	items, total, err := o.SearchByConditions(ctx, expr, search.Query{OrderBy: "cod-text-lines", Size: 1})
	if err != nil || total != 4 || len(items) != 1 || items[0].FilePath != "b.txt" {
		t.Fatalf("max-file = (%d items, total %d, err %v), want b.txt/4", len(items), total, err)
	}

	// 无 OrderBy：默认 updated_at 倒序口径不变（回归护栏）
	if _, _, err := o.SearchByConditions(ctx, expr, search.Query{}); err != nil {
		t.Fatal(err)
	}
}

// pathsOf 路径串（排序断言用）。
func pathsOf(items []repo.FileMetadata) string {
	ps := make([]string, len(items))
	for i := range items {
		ps[i] = items[i].FilePath
	}
	return strings.Join(ps, ",")
}

// TestIndexCatalog 目录透传：IndexCatalog = Index.Catalog 的门面
// （list_index_fields 工具入口）；未装配返回 nil。
func TestIndexCatalog(t *testing.T) {
	cat := []indexer.FieldInfo{{Field: "f", Kind: indexer.KindEnum, Values: []string{"v"}}}
	idx := &memIndex{catalog: cat}
	o, err := New(Options{DataDir: "x", Store: newMemStore(), Index: idx})
	if err != nil {
		t.Fatal(err)
	}
	if got := o.IndexCatalog(); len(got) != 1 || got[0].Field != "f" || got[0].Values[0] != "v" {
		t.Fatalf("IndexCatalog = %+v, want stub 目录透传", got)
	}

	o2, err := New(Options{DataDir: "x", Store: newMemStore()})
	if err != nil {
		t.Fatal(err)
	}
	if got := o2.IndexCatalog(); got != nil {
		t.Fatalf("未装配索引应返回 nil, got %+v", got)
	}
}

func TestRebuildIndex(t *testing.T) {
	ctx := context.Background()
	ms := newMemStore()
	if _, err := ms.UpsertMetadata(ctx, &repo.FileMetadata{
		FilePath:   "a.txt",
		Attributes: describer.JSONFromAttrs(map[string]any{"cod-text-lines": 3}),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.UpsertMetadata(ctx, &repo.FileMetadata{
		FilePath:   "b.txt",
		Attributes: describer.JSONFromAttrs(map[string]any{"cod-text-lines": 7}),
	}); err != nil {
		t.Fatal(err)
	}

	idx := &memIndex{}
	o, err := New(Options{DataDir: "x", Store: ms, Index: idx})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.RebuildIndex(ctx); err != nil {
		t.Fatal(err)
	}
	all, rebuilds := idx.snapshot()
	if rebuilds != 1 || len(all) != 2 {
		t.Fatalf("rebuild = %d entries, %d calls; want 2 entries, 1 call", len(all), rebuilds)
	}
	if _, ok := all["uuid-a.txt"]; !ok {
		t.Fatalf("uuid-a.txt missing from rebuild: %v", all)
	}
	if _, err := ms.UpsertMetadata(ctx, &repo.FileMetadata{
		FilePath: "corrupt.txt", Attributes: []byte(`["unexpected array"]`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := o.RebuildIndex(ctx); err == nil {
		t.Fatal("expected rebuild to reject malformed attribute snapshots")
	}
	if _, rebuilds := idx.snapshot(); rebuilds != 1 {
		t.Fatalf("invalid snapshots were published: %d rebuilds", rebuilds)
	}

	// 未装配索引源 → 明确报错
	o2, err := New(Options{DataDir: "x", Store: newMemStore()})
	if err != nil {
		t.Fatal(err)
	}
	if err := o2.RebuildIndex(ctx); err == nil {
		t.Fatal("expected error without index source")
	}
}

func TestDurableMaintenanceRefreshesCurrentUUIDState(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newMemStore()
	idx := &memIndex{}
	o, err := New(Options{DataDir: dir, Store: store, Sink: idx})
	if err != nil {
		t.Fatal(err)
	}
	uuid := intakeSeed(t, store, dir, "old.txt", "hello")
	if err := o.NotifyMaintenance(ctx, uuid, string(KindModify), "old.txt", "s1", Actor{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	all, _ := idx.snapshot()
	if len(all) != 1 || all[uuid]["cod-basic-name-pattern"] != "plain" {
		t.Fatalf("indexed attrs = %#v", all)
	}
	if len(store.jobs) != 0 {
		t.Fatalf("completed job remains: %#v", store.jobs)
	}
	feed := managerIndexSink{orch: o}
	feed.Update(uuid, nil, map[string]any{"cod-basic-name-pattern": "manual"})
	all, _ = idx.snapshot()
	if all[uuid]["cod-basic-name-pattern"] != "plain" {
		t.Fatalf("adapter did not read DB snapshot: %#v", all[uuid])
	}

	// Worker restart semantics: an already prepared task re-reads latest DB path.
	store.rename(t, "old.txt", "screenshot.txt")
	id, err := store.PrepareMaintenance(ctx, uuid, string(KindMove), "s2", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishMaintenance(ctx, id, "ready", ""); err != nil {
		t.Fatal(err)
	}
	if err := o.RetryMaintenance(ctx, 10); err != nil {
		t.Fatal(err)
	}
	all, _ = idx.snapshot()
	if all[uuid]["cod-basic-name-pattern"] != "screenshot" {
		t.Fatalf("rename attrs = %#v", all[uuid])
	}
	if _, ok := store.jobs[id]; ok {
		t.Fatal("successful recovery job remains")
	}
}

func TestMaintenanceJobsForDeletedUUID(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newMemStore()
	idx := &memIndex{}
	o, err := New(Options{DataDir: dir, Store: store, Sink: idx})
	if err != nil {
		t.Fatal(err)
	}
	uuid := intakeSeed(t, store, dir, "retry.txt", "body")
	job, err := store.PrepareMaintenance(ctx, uuid, "modify", "s1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.PrepareMaintenance(ctx, uuid, "move", "s2", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := o.RecoverMaintenanceClaims(ctx); err != nil {
		t.Fatal(err)
	}
	store.rows["retry.txt"].IsDeleted = true
	if err := o.RetryMaintenance(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.jobs[job]; ok {
		t.Fatal("deleted object maintenance should complete after index removal")
	}
}

func TestDeleteMaintenanceDoesNotDeadlock(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	ix := indexer.New()
	uuid, err := store.UpsertMetadata(ctx, &repo.FileMetadata{FilePath: "delete.txt", Attributes: describer.JSONFromAttrs(map[string]any{"k": "v"})})
	if err != nil {
		t.Fatal(err)
	}
	ix.Update(uuid, nil, map[string]any{"k": "v"})
	o, err := New(Options{DataDir: t.TempDir(), Store: store, Sink: ix})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- o.Delete(ctx, "delete.txt", "s") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("delete deadlocked")
	}
	got, err := ix.Query(indexer.Leaf("k", indexer.OpEq, "v"))
	if err != nil || len(got) != 0 {
		t.Fatalf("deleted index mount remains: %v %v", got, err)
	}
}

func TestMaintenanceFailureRetryReadsCurrentFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newMemStore()
	ix := indexer.New()
	uuid, err := store.UpsertMetadata(ctx, &repo.FileMetadata{FilePath: "retry.txt"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := New(Options{DataDir: dir, Store: store, Sink: ix})
	if err != nil {
		t.Fatal(err)
	}
	err = o.NotifyMaintenance(ctx, uuid, "modify", "retry.txt", "s", Actor{Name: "alice"})
	if err == nil || len(store.jobs) != 1 {
		t.Fatalf("failure lost task: %v %#v", err, store.jobs)
	}
	var id int64
	for key, job := range store.jobs {
		id = key
		if job.Attempts != 1 {
			t.Fatalf("attempts=%d", job.Attempts)
		}
	}
	intakeSeed(t, store, dir, "retry.txt", "current content")
	if err := o.RetryMaintenance(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.jobs[id]; ok {
		t.Fatal("retry did not complete")
	}
	got, err := ix.Query(indexer.Leaf("cod-basic-textish", indexer.OpEq, true))
	if err != nil || len(got) != 1 || got[0] != uuid {
		t.Fatalf("current file not indexed: %v %v", got, err)
	}
}

func TestSubmitWriteCompletesMaintenanceJob(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newMemStore()
	ix := indexer.New()
	o, err := New(Options{DataDir: dir, Store: store, Sink: ix})
	if err != nil {
		t.Fatal(err)
	}
	// The queued path has since been reused by a different file.
	uuid := intakeSeed(t, store, dir, "renamed.txt", "hello world")
	intakeSeed(t, store, dir, "doc.txt", "replacement")
	jobID, err := store.PrepareMaintenance(ctx, uuid, string(KindWrite), "s1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	o.Start(ctx)
	if ok := o.Submit(Event{Kind: KindWrite, Path: "doc.txt", UUID: uuid, MaintenanceJobID: jobID, SessionID: "s1", Actor: Actor{Name: "alice"}}); !ok {
		t.Fatal("submit rejected")
	}
	o.Stop()

	store.mu.Lock()
	remaining := len(store.jobs)
	store.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected maintenance job to be marked done and removed, got %d remaining: %#v", remaining, store.jobs)
	}
	got, err := ix.Query(indexer.Leaf("cod-basic-textish", indexer.OpEq, true))
	if err != nil || len(got) != 1 || got[0] != uuid {
		t.Fatalf("file not indexed after submit: %v %v", got, err)
	}
}

func TestSubmitDroppedPromotesMaintenanceJobToReady(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newMemStore()
	ix := indexer.New()
	o, err := New(Options{DataDir: dir, Store: store, Sink: ix, QueueCap: 1})
	if err != nil {
		t.Fatal(err)
	}
	u1 := intakeSeed(t, store, dir, "a.txt", "first")
	u2 := intakeSeed(t, store, dir, "b.txt", "second")
	j1, _ := store.PrepareMaintenance(ctx, u1, string(KindWrite), "s1", "alice")
	j2, _ := store.PrepareMaintenance(ctx, u2, string(KindWrite), "s1", "alice")

	// Do not start worker yet so the second submit overflows the queue of capacity 1.
	if !o.Submit(Event{Kind: KindWrite, Path: "a.txt", UUID: u1, MaintenanceJobID: j1}) {
		t.Fatal("first submit should succeed")
	}
	if o.Submit(Event{Kind: KindWrite, Path: "b.txt", UUID: u2, MaintenanceJobID: j2}) {
		t.Fatal("second submit should be dropped when queue is full")
	}
	store.mu.Lock()
	st2 := store.jobStates[j2]
	store.mu.Unlock()
	if st2 != "ready" {
		t.Fatalf("dropped event job state = %q, want ready", st2)
	}
	// RetryMaintenance should pick up the ready job j2 without needing a process restart.
	if err := o.RetryMaintenance(ctx, 10); err != nil {
		t.Fatal(err)
	}
	got, err := ix.Query(indexer.Leaf("cod-basic-textish", indexer.OpEq, true))
	if err != nil || len(got) != 1 || got[0] != u2 {
		t.Fatalf("dropped job not recovered by RetryMaintenance: %v %v", got, err)
	}
}

type coreMgrStoreAdapter struct {
	*memStore
}

func (a coreMgrStoreAdapter) ListMetaPage(ctx context.Context, since string, limit int) ([]manager.MetaRow, error) {
	items, err := a.ListMetadataPage(ctx, since, limit)
	if err != nil {
		return nil, err
	}
	out := make([]manager.MetaRow, 0, len(items))
	for _, m := range items {
		if m.IsDeleted {
			continue
		}
		out = append(out, toMgrMetaRow(&m))
	}
	return out, nil
}
func (a coreMgrStoreAdapter) ListMetaPageAll(ctx context.Context, since string, limit int) ([]manager.MetaRow, error) {
	return a.ListMetaPage(ctx, since, limit)
}
func (a coreMgrStoreAdapter) GetMeta(ctx context.Context, path string) (*manager.MetaRow, error) {
	m, err := a.GetMetadata(ctx, path)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	row := toMgrMetaRow(m)
	return &row, nil
}
func (a coreMgrStoreAdapter) UpsertMeta(ctx context.Context, rec manager.MetaRecord) (string, error) {
	sz := rec.SizeBytes
	cs := rec.Checksum
	return a.UpsertMetadata(ctx, &repo.FileMetadata{
		FilePath:   rec.Path,
		SizeBytes:  &sz,
		Checksum:   &cs,
		Attributes: rec.Attributes,
	})
}
func (a coreMgrStoreAdapter) GetMetaByUUID(context.Context, string) (*manager.FileRef, error) {
	return nil, nil
}
func (a coreMgrStoreAdapter) GetMetaByUUIDs(context.Context, []string) (map[string]*manager.FileRef, error) {
	return nil, nil
}
func (a coreMgrStoreAdapter) ReverseCopiedFrom(context.Context, string) ([]manager.MetaRow, error) {
	return nil, nil
}
func (a coreMgrStoreAdapter) MarkMissing(context.Context, string) (int, error) { return 0, nil }
func (a coreMgrStoreAdapter) ResetMissing(context.Context, string) error       { return nil }
func (a coreMgrStoreAdapter) SoftDeleteMeta(ctx context.Context, path string) error {
	return a.SoftDeleteMetadata(ctx, path)
}
func (a coreMgrStoreAdapter) ReserveMeta(context.Context, string) (string, error)  { return "", nil }
func (a coreMgrStoreAdapter) CompleteIntake(context.Context, string, string) error { return nil }
func (a coreMgrStoreAdapter) ArchiveFailedIntake(context.Context, string, string) error {
	return nil
}
func (a coreMgrStoreAdapter) ListPendingIntakes(context.Context) ([]manager.IntakeOperation, error) {
	return nil, nil
}
func (a coreMgrStoreAdapter) CreateDirectory(context.Context, string) error { return nil }
func (a coreMgrStoreAdapter) ListDirectoryPaths(context.Context) ([]string, error) {
	return nil, nil
}
func (a coreMgrStoreAdapter) DirectoryExists(context.Context, string) (bool, error) {
	return false, nil
}
func (a coreMgrStoreAdapter) MoveMeta(context.Context, string, string) (string, error) {
	return "", nil
}

func toMgrMetaRow(m *repo.FileMetadata) manager.MetaRow {
	r := manager.MetaRow{
		Path:       m.FilePath,
		UUID:       m.UUID,
		Scope:      m.Scope,
		Attributes: m.Attributes,
		IsDeleted:  m.IsDeleted,
	}
	if m.Checksum != nil {
		r.Checksum = *m.Checksum
	}
	if m.SizeBytes != nil {
		r.SizeBytes = *m.SizeBytes
	}
	return r
}

func TestBoundManagerAnalyzeAndBackfillNoDeadlockAndPreserveLLM(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newMemStore()
	ix := indexer.New()
	o, err := New(Options{DataDir: dir, Store: store, Sink: ix})
	if err != nil {
		t.Fatal(err)
	}
	mgr := manager.New(coreMgrStoreAdapter{store}, dir, o.ManagerIndexSinkBound(), func(p string) string {
		_, mt := service.InferFileMeta(p)
		return mt
	}, manager.DownloadConfig{})
	o.BindManager(mgr)

	uuid := intakeSeed(t, store, dir, "concurrent.txt", "hello world\nline two\n")

	// Run Describe and AnalyzeFile/Backfill concurrently under timeout to verify no deadlock and LLM attribute preservation.
	done := make(chan error, 3)
	go func() {
		_, err := o.Describe(ctx, DescribeRequest{
			Path:       "concurrent.txt",
			Attributes: map[string]any{"sp-llm-topic": "testing"},
		}, "s-desc")
		done <- err
	}()
	go func() {
		_, err := o.AnalyzeFile(ctx, mgr, "concurrent.txt")
		done <- err
	}()
	go func() {
		_, err := o.Backfill(ctx, mgr, 10)
		done <- err
	}()

	for i := 0; i < 3; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("concurrent op failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("AnalyzeFile / Backfill / Describe deadlocked")
		}
	}

	gotLLM, err := ix.Query(indexer.Leaf("sp-llm-topic", indexer.OpEq, "testing"))
	if err != nil || len(gotLLM) != 1 || gotLLM[0] != uuid {
		t.Fatalf("sp-llm-topic lost or not indexed: %v %v", gotLLM, err)
	}
	gotCod, err := ix.Query(indexer.Leaf("cod-basic-textish", indexer.OpEq, true))
	if err != nil || len(gotCod) != 1 || gotCod[0] != uuid {
		t.Fatalf("cod-basic-textish not indexed: %v %v", gotCod, err)
	}
}

func TestWriteEventMergesInlineLLMAttributes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newMemStore()
	ix := indexer.New()
	o, err := New(Options{DataDir: dir, Store: store, Sink: ix})
	if err != nil {
		t.Fatal(err)
	}
	uuid := intakeSeed(t, store, dir, "inline-llm.txt", "hello inline llm\n")
	o.Start(ctx)
	o.Submit(Event{
		Kind: KindWrite,
		Path: "inline-llm.txt",
		UUID: uuid,
		Agent: &AgentMeta{
			Attributes: map[string]any{
				"llm-semantic-type": "note",
				"sp-llm-character":  "Mabel",
				"cod-text-lines":    9999, // read-only cod-* must be rejected by LLMStore
			},
		},
	})
	o.Stop()

	gotSem, err := ix.Query(indexer.Leaf("llm-semantic-type", indexer.OpEq, "note"))
	if err != nil || len(gotSem) != 1 || gotSem[0] != uuid {
		t.Fatalf("inline llm-semantic-type not indexed: %v %v", gotSem, err)
	}
	gotCustom, err := ix.Query(indexer.Leaf("sp-llm-character", indexer.OpEq, "Mabel"))
	if err != nil || len(gotCustom) != 1 || gotCustom[0] != uuid {
		t.Fatalf("inline sp-llm-character not indexed: %v %v", gotCustom, err)
	}
	gotSpoof, err := ix.Query(indexer.Leaf("cod-text-lines", indexer.OpEq, 9999))
	if err != nil || len(gotSpoof) != 0 {
		t.Fatalf("cod-text-lines spoof should be rejected: %v %v", gotSpoof, err)
	}
}
