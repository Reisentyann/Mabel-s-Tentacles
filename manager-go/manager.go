// 文件：manager-go/manager.go —— 管理机门面：文件位置与谱系的唯一知情者（架构设计.md 第 4 节）
// 修改：2026-10-14（日期由 fresh-header.ps1 刷新）

package manager

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// IndexSink 索引喂食通道：T2 回填 / T3 重分析写库后、幽灵软删后经它通知索引。
// 这是管理机侧唯一在用的喂索引路径，不是兼容残留——删掉它回填后索引就不更新。
// 装配时传编排机的 ManagerIndexSinkBound()：它在 updateMu 内按 uuid 重读 DB 快照再喂索引，
// 管理机本身不持有、不 import 索引机。nil = 不喂食。
type IndexSink interface {
	Update(uuid string, old, new map[string]any)
}

// Manager 协调文件内容和元数据。通过 New 构造，首次使用后不可复制。
type Manager struct {
	intake     sync.RWMutex // 入库持读锁；清理执行持写锁等待在途发布。
	mutation   sync.Mutex   // 单实例修改与移动串行。
	store      Store
	dataDir    string // 文件系统根（updater 读盘 / placement 改名）
	sink       IndexSink
	metaUpdate func(fn func() error) error // 可选：逐文件 DB 元数据读改写与索引发布的串行临界区钩子
	extMime    func(path string) string    // 扩展名→MIME 推导（装配层注入；与 mime_type 顶层列同源，cod-basic-mime-match 的对比口径；nil = 不产该字段）
	buf        *fileBuffer                 // 取件缓冲区（fetch 域 Open/Read 的快速路径；纯派生态，可丢可清）
	download   DownloadConfig              // 下载票据域配置（Secret/BaseURL；装配层注入，空 = 下载未启用）
}

// SetMetaUpdateRunner 注入逐文件 DB 元数据读改写与索引发布的串行执行钩子（如编排机的 updateMu）。
// 注入后，T2/T3 的 GetMeta->MergeResults->UpsertMeta->sink.Update 与幽灵 SoftDeleteMeta->sink.Update
// 在同一临界区内执行。
func (m *Manager) SetMetaUpdateRunner(runner func(fn func() error) error) {
	m.metaUpdate = runner
}

func (m *Manager) runMetaUpdate(fn func() error) error {
	if m.metaUpdate != nil {
		return m.metaUpdate(fn)
	}
	return fn()
}

// CheckStorage probes the same write, sync and hard-link publication used by
// intake. Keep probe files separate from real file paths and remove them on exit.
func (m *Manager) CheckStorage() (err error) {
	if m.dataDir == "" {
		return errors.New("data directory is empty")
	}
	if err := os.MkdirAll(m.dataDir, 0o755); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	probe, err := os.MkdirTemp(m.dataDir, ".startup-check-")
	if err != nil {
		return fmt.Errorf("create storage probe: %w", err)
	}
	target := filepath.Join(probe, "probe")
	defer func() {
		for _, path := range []string{target, target + ".partial", probe} {
			if cleanupErr := os.Remove(path); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("remove storage probe: %w", cleanupErr))
			}
		}
	}()
	if _, err := publishNewFile(target, strings.NewReader("startup check")); err != nil {
		return fmt.Errorf("publish storage probe: %w", err)
	}
	return nil
}

// New 构造管理机。dataDir 为 data 目录根；sink 与 extMime 允许 nil
// （sink=nil 索引不喂食；extMime=nil 时 cod-basic-mime-match 不产出）。
// dl 为下载票据配置（Secret/BaseURL 空 = 下载地址不产出）。
// 取件缓冲区按默认预算构造（64MB / 单条目 5MB，见 buffer.go）。
func New(st Store, dataDir string, sink IndexSink, extMime func(path string) string, dl DownloadConfig) *Manager {
	return &Manager{
		store:    st,
		dataDir:  dataDir,
		sink:     sink,
		extMime:  extMime,
		buf:      newFileBuffer(defaultBufCapBytes, defaultBufMaxEntry),
		download: dl,
	}
}
