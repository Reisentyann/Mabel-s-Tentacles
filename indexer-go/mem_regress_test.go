// 文件：indexer-go/mem_regress_test.go —— 2026-12-10 修复批次回归：ne 与 eq 同口径、multi 收标量、空子表达式、NaN/float32、Rebuild 确定性与等价性、数值桶同值段
// 修改：2026-12-10

package indexer

import (
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"testing"
)

func TestUpdateReleasesEmptyBucketType(t *testing.T) {
	ix := New()
	ix.Update("a", nil, map[string]any{"custom": "old"})
	ix.Update("a", nil, map[string]any{"custom": 42})
	if got := q(t, ix, Leaf("custom", OpGt, 40)); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("numeric query after type change = %v", got)
	}
	ix.Update("a", nil, nil)
	if got := ix.Stats(); got != (Stats{}) {
		t.Fatalf("stats after removing last value = %+v", got)
	}
}

func q(t *testing.T, ix Indexer, e Expr) []string {
	t.Helper()
	got, err := ix.Query(e)
	if err != nil {
		t.Fatalf("query %+v: %v", e, err)
	}
	return got
}

// ne 在数组字段上是元素级「不含」，与 eq 的元素级「含」互补。
func TestNeMultiIsElementLevel(t *testing.T) {
	ix := New()
	ix.Update("a", nil, map[string]any{"tags": []any{"cat", "dog"}})
	ix.Update("b", nil, map[string]any{"tags": []any{"dog"}})
	ix.Update("c", nil, map[string]any{"other": "x"}) // 缺键：ne 不圈
	if got := q(t, ix, Leaf("tags", OpEq, "cat")); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("eq cat = %v", got)
	}
	if got := q(t, ix, Leaf("tags", OpNe, "cat")); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("ne cat = %v, want [b]（a 含 cat 不应命中，c 缺键不应命中）", got)
	}
}

// ne 与 eq 同一套值归一：数字字符串、int/float、bool 与 "true"。
func TestNeAgreesWithEqNormalization(t *testing.T) {
	ix := New()
	ix.Update("a", nil, map[string]any{"n": 3, "flag": true})
	ix.Update("b", nil, map[string]any{"n": 4.0, "flag": false})
	for _, c := range []struct {
		field string
		val   any
	}{{"n", "3"}, {"n", 3.0}, {"n", 3}, {"flag", true}, {"flag", "true"}} {
		eq := q(t, ix, Leaf(c.field, OpEq, c.val))
		ne := q(t, ix, Leaf(c.field, OpNe, c.val))
		if !reflect.DeepEqual(eq, []string{"a"}) || !reflect.DeepEqual(ne, []string{"b"}) {
			t.Errorf("%s %#v: eq=%v ne=%v, want eq=[a] ne=[b]", c.field, c.val, eq, ne)
		}
	}
}

// ne 的值不可作 eq 键时与 eq 同样报错（交上层处理），不静默给全集。
func TestNeBadValueErrorsLikeEq(t *testing.T) {
	ix := New()
	ix.Update("a", nil, map[string]any{"n": 3, "s": "x"})
	if _, err := ix.Query(Leaf("n", OpNe, "abc")); err == nil {
		t.Error("num ne 非数值应报错")
	}
	if _, err := ix.Query(Leaf("s", OpNe, []any{"x"})); err == nil {
		t.Error("enum ne 数组应报错")
	}
	// 从未建桶的字段：没有可比值，有键即 ne（这里无人有键 → 空）
	if got := q(t, ix, Leaf("never", OpNe, "x")); len(got) != 0 {
		t.Errorf("never ne x = %v", got)
	}
}

// 字段首值为数组建了 multi 桶，后来的标量值当单元素挂入，可查可删。
func TestMultiBucketAcceptsScalar(t *testing.T) {
	ix := New()
	ix.Update("a", nil, map[string]any{"f": []any{"x"}})
	ix.Update("b", nil, map[string]any{"f": "y"})
	if got := q(t, ix, Leaf("f", OpEq, "y")); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("eq y = %v, want [b]", got)
	}
	ix.Update("b", nil, map[string]any{"f": "z"})
	if got := q(t, ix, Leaf("f", OpEq, "y")); len(got) != 0 {
		t.Fatalf("旧标量未摘除: %v", got)
	}
	if got := q(t, ix, Leaf("f", OpEq, "z")); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("eq z = %v", got)
	}
}

// 空子表达式：索引求值与 Leaves()（SQL 降级）同口径——跳过空子项。
func TestEmptySubExpr(t *testing.T) {
	ix := New()
	ix.Update("a", nil, map[string]any{"k": "v"})
	ix.Update("b", nil, map[string]any{"k": "w"})
	kv := Leaf("k", OpEq, "v")

	for name, e := range map[string]Expr{
		"And(kv, 空)":      And(kv, Expr{}),
		"Or(kv, 空)":       Or(kv, Expr{}),
		"And(kv, And(空))": And(kv, And(Expr{})),
	} {
		if got := q(t, ix, e); !reflect.DeepEqual(got, []string{"a"}) {
			t.Errorf("%s = %v, want [a]", name, got)
		}
	}
	if ls, ok := And(kv, Expr{}).Leaves(); !ok || len(ls) != 1 {
		t.Errorf("Leaves = %v %v, want 1 叶", ls, ok)
	}

	// 整体为空的嵌套结构都算空：空集，不当全集
	for name, e := range map[string]Expr{
		"And(空)":      And(Expr{}),
		"Or(空, 空)":    Or(Expr{}, Expr{}),
		"Not(空)":      Not(Expr{}),
		"Not(And(空))": Not(And(Expr{})),
	} {
		if !e.IsEmpty() {
			t.Errorf("%s.IsEmpty() = false", name)
		}
		if got := q(t, ix, e); len(got) != 0 {
			t.Errorf("%s = %v, want 空集", name, got)
		}
	}
	// Not(非空) 不受影响
	if got := q(t, ix, Not(kv)); !reflect.DeepEqual(got, []string{"b"}) {
		t.Errorf("Not(kv) = %v", got)
	}
}

// NaN 不进桶（会破坏二分有序前提）；float32 可作枚举键。
func TestNaNAndFloat32(t *testing.T) {
	ix := New()
	ix.Update("a", nil, map[string]any{"n": 1.0})
	ix.Update("nan", nil, map[string]any{"n": math.NaN()})
	ix.Update("c", nil, map[string]any{"n": 5.0})
	ix.Update("b", nil, map[string]any{"n": 3.0})
	if got := q(t, ix, Leaf("n", OpRange, []any{0, 10})); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("range = %v", got)
	}
	if got := q(t, ix, Leaf("n", OpGt, 2)); !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Fatalf("gt 2 = %v", got)
	}
	if _, err := ix.Query(Leaf("n", OpEq, "NaN")); err == nil {
		t.Error("eq \"NaN\" 应作非数值报错")
	}
	// NaN 首值不建桶
	ix2 := New()
	ix2.Update("x", nil, map[string]any{"m": math.NaN()})
	if s := ix2.Stats(); s.Fields != 0 {
		t.Errorf("NaN 建了桶: %+v", s)
	}

	ix3 := New()
	ix3.Update("s", nil, map[string]any{"e": "str"}) // 先建 enum 桶
	ix3.Update("f", nil, map[string]any{"e": float32(1.5)})
	if got := q(t, ix3, Leaf("e", OpEq, 1.5)); !reflect.DeepEqual(got, []string{"f"}) {
		t.Errorf("float32 枚举键 = %v", got)
	}
}

// 数值桶同值段很长时（如全库 cod-basic-ver=4），按 uuid 精确删改。
func TestNumBucketLongSameValueRun(t *testing.T) {
	ix := New()
	all := map[string]map[string]any{}
	for i := 0; i < 500; i++ {
		all[fmt.Sprintf("u%03d", i)] = map[string]any{"ver": 4}
	}
	_ = ix.Rebuild(all)
	ix.Update("u250", nil, map[string]any{"ver": 5})
	ix.Update("u250", nil, map[string]any{"ver": 5}) // 幂等
	ix.Update("u100", nil, nil)
	if got := q(t, ix, Leaf("ver", OpEq, 4)); len(got) != 498 {
		t.Fatalf("ver=4 数 = %d, want 498", len(got))
	}
	if got := q(t, ix, Leaf("ver", OpEq, 5)); !reflect.DeepEqual(got, []string{"u250"}) {
		t.Fatalf("ver=5 = %v", got)
	}
	if s := ix.Stats(); s.Mounts != 499 {
		t.Fatalf("mounts = %d, want 499", s.Mounts)
	}
}

// Rebuild（批量装载 + 收尾排序）与逐条 Update 建出的索引完全等价。
func TestRebuildEquivalentToUpdates(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	all := map[string]map[string]any{}
	for i := 0; i < 300; i++ {
		a := map[string]any{
			"n":    float64(r.Intn(10)), // 大量同值
			"lang": []string{"zh", "en", "ja"}[r.Intn(3)],
			"tags": []any{fmt.Sprint("t", r.Intn(5)), fmt.Sprint("t", r.Intn(5))},
		}
		if r.Intn(4) == 0 {
			delete(a, "n")
		}
		all[fmt.Sprintf("u%03d", i)] = a
	}
	rebuilt := New()
	_ = rebuilt.Rebuild(all)
	inc := New()
	for uuid, a := range all {
		inc.Update(uuid, nil, a)
	}
	if !reflect.DeepEqual(rebuilt.Catalog(), inc.Catalog()) {
		t.Fatalf("catalog 不一致:\n rebuild=%+v\n update=%+v", rebuilt.Catalog(), inc.Catalog())
	}
	for _, e := range []Expr{
		Leaf("n", OpRange, []any{2, 6}),
		Leaf("n", OpEq, 3),
		Leaf("n", OpGt, 7),
		Leaf("n", OpLt, 1),
		Leaf("n", OpNe, 5),
		And(Leaf("lang", OpEq, "zh"), Not(Leaf("tags", OpEq, "t1"))),
	} {
		if a, b := q(t, rebuilt, e), q(t, inc, e); !reflect.DeepEqual(a, b) {
			t.Errorf("%+v: rebuild=%v update=%v", e, a, b)
		}
	}
	// 数值桶内部保持 (val, uuid) 全序
	nb := rebuilt.(*memIndexer).buckets["n"].(*numBucket)
	for i := 1; i < len(nb.sorted); i++ {
		x, y := nb.sorted[i-1], nb.sorted[i]
		if x.val > y.val || (x.val == y.val && x.uuid >= y.uuid) {
			t.Fatalf("未全序: %v 在 %v 之前", x, y)
		}
	}
}

// 字段类型混杂时，Rebuild 建出的桶型每次相同（按 uuid 升序取首值）。
func TestRebuildBucketKindDeterministic(t *testing.T) {
	all := map[string]map[string]any{}
	for i := 0; i < 50; i++ {
		var v any = float64(i)
		if i%2 == 1 {
			v = fmt.Sprint("s", i)
		}
		all[fmt.Sprintf("u%02d", i)] = map[string]any{"mixed": v}
	}
	var first FieldKind
	for round := 0; round < 30; round++ {
		ix := New()
		_ = ix.Rebuild(all)
		k := ix.Catalog()[0].Kind
		if round == 0 {
			first = k
		} else if k != first {
			t.Fatalf("第 %d 轮桶型 %s ≠ 首轮 %s", round, k, first)
		}
	}
	if first != KindNum { // u00 的值是数字
		t.Fatalf("桶型 = %s, want num（首个 uuid u00 为数值）", first)
	}
}

// 全库同值数值字段的重建开销（修复前 4 万文件约 8.5s）。
func BenchmarkRebuildSameValue(b *testing.B) {
	for _, n := range []int{10000, 40000} {
		all := make(map[string]map[string]any, n)
		for i := 0; i < n; i++ {
			all[fmt.Sprintf("u%06d", i)] = map[string]any{"cod-basic-ver": 4.0, "size": float64(i)}
		}
		b.Run(fmt.Sprint("n=", n), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				_ = New().Rebuild(all)
			}
		})
	}
}
