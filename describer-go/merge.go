// 文件：describer-go/merge.go —— cod 轨合并：家族整族替换 + cod-<family>-ver/-at 刷新（纯 JSON 操作）
// 修改：2026-09-03（日期由 fresh-header.ps1 刷新）

package describer

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// ParseAttrs 反序列化 attributes，解析失败返回 error。
// 空输入与 JSON null → 空 map；返回的 map 永不为 nil。
//
// 读-改-写路径应优先用它：解析失败时**不要**合并写回，
// 否则空 map 会覆盖库里原有的 llm-* 等全部字段。
func ParseAttrs(raw json.RawMessage) (map[string]any, error) {
	m := map[string]any{}
	if len(raw) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return map[string]any{}, fmt.Errorf("describer: parse attributes: %w", err)
	}
	if m == nil { // 输入是 JSON null 时 Unmarshal 会把 m 置为 nil
		m = map[string]any{}
	}
	return m, nil
}

// AttrsFromJSON 反序列化 attributes（兼容入口，只读场景用）。
// 解析失败时打 WARN 并返回空 map；永不返回 nil。
// 要写回数据库的调用方请改用 ParseAttrs。
func AttrsFromJSON(raw json.RawMessage) map[string]any {
	m, err := ParseAttrs(raw)
	if err != nil {
		slog.Warn("describer: corrupt attributes JSON treated as empty", "error", err, "bytes", len(raw))
	}
	return m
}

// JSONFromAttrs 序列化 attributes（空 map → "{}"）。
func JSONFromAttrs(m map[string]any) json.RawMessage {
	if m == nil || len(m) == 0 {
		return json.RawMessage("{}")
	}
	b, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}

// MergeResults 把一次 Analyze 的全部家族结果整族合并进 existing
// （读-改-写由调用方负责持久化）。每个家族：先清 cod-<family>-* 旧键与
// SPPurge 前缀旧键，再写新键，并刷新 cod-<family>-ver / -at
// （版本号见字段字典第 10.1 节，陈旧判定见 IsStale）。
//
// 模型轨（llm-*）不走这里——唯一写入口是 llm 子包的 LLMStore。
func MergeResults(existing map[string]any, results []Result, now time.Time) map[string]any {
	merged := make(map[string]any, len(existing)+16)
	for k, v := range existing {
		merged[k] = v
	}
	for _, r := range results {
		codPrefix := "cod-" + r.Family + "-"
		for k := range merged {
			if strings.HasPrefix(k, codPrefix) {
				delete(merged, k)
			}
		}
		for _, p := range r.SPPurge {
			for k := range merged {
				if strings.HasPrefix(k, p) {
					delete(merged, k)
				}
			}
		}
		for k, v := range r.Attrs {
			merged[k] = v
		}
		if r.Ver > 0 {
			merged["cod-"+r.Family+"-ver"] = r.Ver
		}
		merged["cod-"+r.Family+"-at"] = now.Unix()
	}
	return merged
}
