// 文件：mcp-server-go/core/maintenance.go —— 文件修改与移动门面：先记录意图、维护文件、统一分析并恢复重试
// 修改：2026-10-14（日期由 fresh-header.ps1 刷新）

package core

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
	"github.com/Reisentyann/Mabel-s-Tentacles/manager-go"
	"github.com/Reisentyann/Mabel-s-Tentacles/mcp-server-go/internal/repo"
)

type managerIndexSink struct {
	orch   *Orchestrator
	locked bool
}

func (s managerIndexSink) Update(uuid string, old, next map[string]any) {
	if !s.locked {
		s.orch.updateMu.Lock()
		defer s.orch.updateMu.Unlock()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := s.orch.opts.Store.GetMetadataByUUIDs(ctx, []string{uuid})
	if err != nil {
		// Manager already committed a complete snapshot. Preserve the update if
		// the authoritative read is temporarily unavailable; startup rebuild can
		// reconcile any concurrent change later.
		slog.Warn("manager index notification using committed snapshot", "uuid", uuid, "error", err)
		if s.orch.opts.Sink != nil {
			s.orch.opts.Sink.Update(uuid, old, next)
		}
		return
	}
	meta := rows[uuid]
	if meta == nil {
		return
	}
	next = describer.AttrsFromJSON(meta.Attributes)
	if meta.IsDeleted {
		next = nil
	}
	if s.orch.opts.Sink != nil {
		s.orch.opts.Sink.Update(uuid, old, next)
	}
}

// ManagerIndexSink adapts manager T2/T3 updates through the orchestrator's
// single serialization point; manager-go remains unaware of the indexer.
func (o *Orchestrator) ManagerIndexSink() manager.IndexSink { return managerIndexSink{orch: o} }

// BindManager 为管理机注入逐文件 DB 读改写与索引发布的串行临界区钩子（持 updateMu）。
// 绑定后，T2/T3 无论从何处调用，其 GetMeta->MergeResults->UpsertMeta->sink.Update
// 都与编排机的 execute/Describe/runMaintenance 互斥且不会重入死锁。
func (o *Orchestrator) BindManager(mgr *manager.Manager) {
	if mgr == nil {
		return
	}
	mgr.SetMetaUpdateRunner(func(fn func() error) error {
		o.updateMu.Lock()
		defer o.updateMu.Unlock()
		return fn()
	})
}

// ManagerIndexSinkBound 返回已假定外层由 BindManager 持 updateMu 的索引适配器（避免重入死锁）。
func (o *Orchestrator) ManagerIndexSinkBound() manager.IndexSink {
	return managerIndexSink{orch: o, locked: true}
}

// AnalyzeFile T3 编排门面：委托管理机执行单文件重分析（由 BindManager 保护逐文件读改写临界区）。
func (o *Orchestrator) AnalyzeFile(ctx context.Context, mgr *manager.Manager, path string) (*manager.AnalyzeReport, error) {
	if mgr == nil {
		return nil, fmt.Errorf("manager not wired")
	}
	return mgr.AnalyzeFile(ctx, path)
}

// Backfill T2 编排门面：委托管理机执行一轮批量回填（由 BindManager 逐文件保护读改写临界区，不长时间独占整轮锁）。
func (o *Orchestrator) Backfill(ctx context.Context, mgr *manager.Manager, batch int) (int, error) {
	if mgr == nil {
		return 0, fmt.Errorf("manager not wired")
	}
	return mgr.Backfill(ctx, batch)
}

// runMaintenance 串行保护维护、分析、人工标注及恢复。单实例限定。
func (o *Orchestrator) runMaintenance(ctx context.Context, uuid string, ev Event, change func() error) error {
	o.updateMu.Lock()
	defer o.updateMu.Unlock()
	st, ok := o.opts.Store.(repo.MaintenanceStore)
	if !ok {
		return fmt.Errorf("core: durable maintenance not wired")
	}
	start := time.Now()
	id, err := st.PrepareMaintenance(ctx, uuid, string(ev.Kind), ev.SessionID, ev.Actor.Name)
	if err != nil {
		return fmt.Errorf("prepare maintenance: %w", err)
	}
	if err = change(); err != nil {
		// 发布可能已完成而返回错误。保留任务并重读事实，绝不重放文件修改。
		// Never discard intent based on an uncertain read. Retrying only re-reads
		// current DB state; it never repeats append/move/delete side effects.
		stateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		stateErr := st.FinishMaintenance(stateCtx, id, "ready", err.Error())
		cancel()
		slog.Error("file maintenance failed", "uuid", uuid, "path", ev.Path, "kind", ev.Kind, "session", ev.SessionID, "user", ev.Actor.Name, "job", id, "error", err, "state_error", stateErr, "duration", time.Since(start).String())
		return err
	}
	// prepared 也可恢复，ready 写失败不会丢失已完成文件操作。
	if err := st.FinishMaintenance(ctx, id, "ready", ""); err != nil {
		return fmt.Errorf("file maintenance completed; job %d awaits recovery: %w", id, err)
	}
	return o.processMaintenance(ctx, st, repo.MaintenanceJob{ID: id, UUID: uuid, Kind: string(ev.Kind), Session: ev.SessionID, User: ev.Actor.Name})
}

func (o *Orchestrator) processMaintenance(ctx context.Context, st repo.MaintenanceStore, job repo.MaintenanceJob) error {
	rows, err := o.opts.Store.GetMetadataByUUIDs(ctx, []string{job.UUID})
	if err == nil {
		meta := rows[job.UUID]
		if meta == nil {
			err = fmt.Errorf("maintenance uuid not found")
		} else if meta.IsDeleted {
			if o.opts.Sink != nil {
				o.opts.Sink.Update(job.UUID, nil, nil)
			}
		} else {
			// 按 UUID 读到当前键后执行，绝不重放追加/移动。
			if pending, ok := o.opts.Store.(interface {
				IsIntakePending(context.Context, string) (bool, error)
			}); ok {
				var yes bool
				yes, err = pending.IsIntakePending(ctx, job.UUID)
				if err == nil && yes {
					err = manager.ErrPending
				}
			}
			if err == nil {
				_, err = o.executeUnlocked(ctx, Event{Kind: KindAnalyze, UUID: job.UUID, Path: meta.FilePath, SessionID: job.Session, Actor: Actor{Name: job.User}})
			}
		}
	}
	if err != nil {
		stateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		stateErr := st.FinishMaintenance(stateCtx, job.ID, "retry", err.Error())
		cancel()
		slog.Error("maintenance refresh failed", "uuid", job.UUID, "job", job.ID, "kind", job.Kind, "session", job.Session, "user", job.User, "error", err, "state_error", stateErr)
		return fmt.Errorf("file operation completed; maintenance job %d awaits retry: %w", job.ID, err)
	}
	if err := st.FinishMaintenance(ctx, job.ID, "done", ""); err != nil {
		stateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		stateErr := st.FinishMaintenance(stateCtx, job.ID, "retry", err.Error())
		slog.Error("maintenance completion failed", "job", job.ID, "uuid", job.UUID, "error", err, "state_error", stateErr)
		return fmt.Errorf("metadata refreshed; maintenance job %d completion pending: %w", job.ID, err)
	}
	slog.Info("maintenance refreshed", "uuid", job.UUID, "job", job.ID, "kind", job.Kind, "session", job.Session, "user", job.User)
	return nil
}

// RetryMaintenance 一轮最多处理 limit 项；三次失败保留记录待人工处理。
// 锁粒度同 Backfill：认领在锁外（DB 侧 SKIP LOCKED 原子认领，不需要 updateMu），
// 每个任务单独持 updateMu、处理完即放——maintenanceLoop 每分钟跑一轮，
// 整轮持锁会让积压任务期间的 agent 写入、llm 标注、T2 回填全部排队。
func (o *Orchestrator) RetryMaintenance(ctx context.Context, limit int) error {
	st, ok := o.opts.Store.(repo.MaintenanceStore)
	if !ok {
		return nil
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	jobs, err := st.PendingMaintenance(ctx, limit)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		slog.Debug("periodic maintenance processing job", "job", job.ID, "uuid", job.UUID, "kind", job.Kind, "attempts", job.Attempts)
		o.updateMu.Lock()
		err := o.processMaintenance(ctx, st, job)
		o.updateMu.Unlock()
		if err != nil {
			slog.Warn("maintenance retry deferred", "job", job.ID, "uuid", job.UUID, "error", err)
		}
	}
	return nil
}

// RecoverMaintenanceClaims releases claims left by a previous process.
func (o *Orchestrator) RecoverMaintenanceClaims(ctx context.Context) error {
	st, ok := o.opts.Store.(repo.MaintenanceStore)
	if !ok {
		return fmt.Errorf("core: durable maintenance not wired")
	}
	return st.RecoverMaintenanceClaims(ctx)
}

// NotifyMaintenance 在现有文件发布后持久化刷新任务；由调用方传入 UUID。
func (o *Orchestrator) NotifyMaintenance(ctx context.Context, uuid, kind, path, session string, actor Actor) error {
	return o.runMaintenance(ctx, uuid, Event{Kind: Kind(kind), Path: path, SessionID: session, Actor: actor}, func() error { return nil })
}

func (o *Orchestrator) ModifyFile(ctx context.Context, mgr *manager.Manager, path, content, mode, session string, actor Actor) error {
	if mgr == nil {
		return fmt.Errorf("manager not wired")
	}
	meta, err := o.opts.Store.GetMetadata(ctx, path)
	if err != nil {
		return err
	}
	if meta == nil {
		return fmt.Errorf("file not found")
	}
	return o.runMaintenance(ctx, meta.UUID, Event{Kind: KindModify, Path: path, SessionID: session, Actor: actor}, func() error { return mgr.Modify(ctx, path, content, mode) })
}

func (o *Orchestrator) MoveFile(ctx context.Context, mgr *manager.Manager, from, to, uuid, parent, name, session string, actor Actor) (*manager.MoveReceipt, error) {
	if mgr == nil {
		return nil, fmt.Errorf("manager not wired")
	}
	if uuid == "" {
		meta, err := o.opts.Store.GetMetadata(ctx, from)
		if err != nil {
			return nil, err
		}
		if meta == nil {
			return nil, fmt.Errorf("file not found")
		}
		uuid = meta.UUID
	}
	if from != "" {
		if meta, err := o.opts.Store.GetMetadata(ctx, from); err == nil && meta != nil && meta.UUID == uuid {
			from = meta.FilePath
		}
	}
	var receipt *manager.MoveReceipt
	err := o.runMaintenance(ctx, uuid, Event{Kind: KindMove, Path: from, SessionID: session, Actor: actor}, func() (err error) {
		if parent != "" {
			receipt, err = mgr.MoveByUUID(ctx, uuid, parent, name)
		} else {
			receipt, err = mgr.Move(ctx, from, to)
		}
		return err
	})
	return receipt, err
}
