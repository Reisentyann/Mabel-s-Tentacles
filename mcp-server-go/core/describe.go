// 文件：mcp-server-go/core/describe.go —— 同步描述入口：LLMStore 闸门 + 单次 Upsert + 喂索引（describe_file 与 HTTP describe 的唯一实现）
// 修改：2026-10-09（日期由 fresh-header.ps1 刷新）

package core

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Reisentyann/Mabel-s-Tentacles/common"
	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go/llm"
	"github.com/Reisentyann/Mabel-s-Tentacles/mcp-server-go/internal/repo"
)

// DescribeRequest 描述提交入参（MCP describe_file 与 HTTP describe 的
// 参数面收敛；两侧壳层只做解析，语义归这里——消灭原有的两处复制粘贴）。
type DescribeRequest struct {
	Path        string
	Title       *string
	Description *string
	Tags        []string
	FileType    *string
	Mode        string         // "append"：描述追加为下一段；其余 = 覆写
	Visibility  string         // public / group / private；空 = 保留既有值
	GroupID     *int64         // group 可见性的组；nil = 不动
	Actor       Actor          // 提交者（无既有行时的归属打标）
	Attributes  map[string]any // llm 轨输入（过 LLMStore 闸门）；nil/空 = 无
}

// DescribeResult 描述提交回执。
type DescribeResult struct {
	Rejected []string // 被闸门拒绝的键（"key(op): 原因"，回传模型自纠错）
}

// Describe 同步入口——为何同步：拒绝列表必须当场回传给模型自纠错，
// 异步会把校验反馈丢进后台。执行：DB 行存在性（物理随机化后行是事实源，
// 明文路径永不在盘上）→ 读旧 attrs/旧描述 → append 拼接 →
// LLMStore.SetMany/Commit（cod-* 只读、受控词表、
// null 墓碑删除、审计戳）→ 单次 Upsert → 喂索引（补上原实现缺的喂食洞：
// llm-* 是可索引字段，改了不喂即索引漂移）。
func (o *Orchestrator) Describe(ctx context.Context, req DescribeRequest, sessionID string) (*DescribeResult, error) {
	o.updateMu.Lock()
	defer o.updateMu.Unlock()
	start := time.Now()

	// 读旧：attrs（llm 合并基底 + sink diff 旧值侧）与旧描述（append 拼接）。
	// 行存在性在此判（物理随机化后行是事实源；describe 不创建行——
	// 无行 = 未入库，404 语义原样保留）
	var oldAttrs map[string]any
	var oldDesc string
	if m, gerr := o.opts.Store.GetMetadata(ctx, req.Path); gerr == nil && m != nil {
		// 写回路径：旧 attrs 损坏时中止，否则空 map 合并会覆盖库里的 llm-* 等字段
		parsed, perr := describer.ParseAttrs(m.Attributes)
		if perr != nil {
			slog.Error("describe: corrupt attributes, write-back aborted", "path", req.Path, "session", sessionID, "error", perr)
			return nil, fmt.Errorf("parse attributes of '%s': %w", req.Path, perr)
		}
		oldAttrs = parsed
		if m.Description != nil {
			oldDesc = *m.Description
		}
	} else if gerr != nil {
		return nil, fmt.Errorf("get metadata: %w", gerr)
	} else {
		return nil, fmt.Errorf("'%s' does not exist", req.Path)
	}

	description := ""
	if req.Description != nil {
		description = *req.Description
	}
	if req.Mode == "append" && oldDesc != "" && description != "" {
		description = oldDesc + "\n\n" + description
	}
	var descPtr *string
	if description != "" {
		descPtr = &description
	}

	// llm 语义字段：LLMStore 中间件（唯一写入口）
	attrs := oldAttrs
	var rejected []string
	if len(req.Attributes) > 0 {
		st := llm.OpenLLM()
		st.SetMany(req.Attributes)
		for _, r := range st.Rejected() {
			slog.Warn("describe attribute rejected by llm middleware",
				"path", req.Path, "session", sessionID,
				"key", r.Key, "op", r.Op, "reason", r.Reason)
			rejected = append(rejected, r.Key+"("+r.Op+"): "+r.Reason)
		}
		attrs = st.Commit(oldAttrs, llm.LLMSourceAgent, time.Now())
	}

	meta := &repo.FileMetadata{
		FilePath:    req.Path,
		Title:       req.Title,
		Description: descPtr,
		Tags:        req.Tags,
		FileType:    req.FileType,
		SessionID:   common.StrPtr(sessionID),
		Visibility:  req.Visibility,
		GroupID:     req.GroupID,
		Attributes:  describer.JSONFromAttrs(attrs),
	}
	// 归属不动（行必在——无行已在读旧处拒绝；owner 矩阵在工具层 CanFile
	// 前置判定，describe 不改归属）
	uuid, err := o.opts.Store.UpsertMetadata(ctx, meta)
	if err != nil {
		slog.Error("describe submit failed",
			"path", req.Path, "session", sessionID,
			"error", err, "duration", time.Since(start).String())
		return nil, fmt.Errorf("upsert metadata: %w", err)
	}
	if o.opts.Sink != nil {
		o.opts.Sink.Update(uuid, oldAttrs, attrs)
	}

	slog.Info("describe submit ok",
		"path", req.Path, "session", sessionID, "mode", req.Mode,
		"rejected", len(rejected), "uuid", uuid,
		"duration", time.Since(start).String())
	return &DescribeResult{Rejected: rejected}, nil
}
