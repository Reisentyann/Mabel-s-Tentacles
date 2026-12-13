// 文件：mcp-server-go/internal/repo/intake_test.go —— PostgreSQL 占位重名保护与管理机适配验证（临时表隔离）
// 修改：2026-10-08（日期由 fresh-header.ps1 刷新）

package repo

import (
	"context"
	"errors"
	"os"
	"testing"

	manager "github.com/Reisentyann/Mabel-s-Tentacles/manager-go"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReserveMetaPostgres(t *testing.T) {
	dsn := os.Getenv("MABEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MABEL_TEST_DATABASE_URL for PostgreSQL integration")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	cfg.MaxConns = 1 // 同一会话使用临时表，绝不接触正式 file_metadata。
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("connect test database failed")
	}
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TEMP TABLE file_metadata (
		file_path text UNIQUE NOT NULL, uuid uuid DEFAULT gen_random_uuid(),
		missing_rounds integer DEFAULT 0, updated_at timestamptz DEFAULT now(),
		is_deleted boolean DEFAULT false, checksum text, title text, owner_id text, visibility text default 'public', moved_from text, copied_from text, attributes jsonb DEFAULT '{}')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `CREATE TEMP TABLE logical_directories(file_path text primary key,uuid uuid unique default gen_random_uuid(),is_deleted boolean default false);
	CREATE TEMP TABLE directory_files(file_uuid uuid primary key,parent_uuid uuid,name text)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `CREATE TEMP TABLE intake_operations (
		uuid uuid primary key, file_path text unique not null, status text not null,
		created_at timestamptz default now(), updated_at timestamptz default now())`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE TEMP TABLE metadata_maintenance_jobs (
		id bigserial PRIMARY KEY, uuid uuid NOT NULL, kind text NOT NULL, status text NOT NULL,
		session_id text NOT NULL DEFAULT '', actor text NOT NULL DEFAULT '',
		attempts int NOT NULL DEFAULT 0, next_attempt_at timestamptz NOT NULL DEFAULT now(),
		updated_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	st := &pgxStore{pool: pool}
	if _, err := pool.Exec(ctx, `CREATE TEMP TABLE move_operations(uuid uuid primary key,source_path text,target_path text,status text,updated_at timestamptz default now(),parent_uuid uuid,display_name text default '',source_extension text default '',target_extension text default '')`); err != nil {
		t.Fatal(err)
	}
	a := NewManagerStore(st)
	uuid, err := a.ReserveMeta(ctx, "~alice/note.txt")
	if err != nil || uuid == "" {
		t.Fatalf("reserve = %q, %v", uuid, err)
	}
	if err := a.CompleteIntake(ctx, "~alice/note.txt", uuid); err != nil {
		t.Fatal(err)
	}
	var intakeJob int64
	if err := pool.QueryRow(ctx, `SELECT id FROM metadata_maintenance_jobs WHERE uuid=$1 AND kind='intake' AND status='prepared'`, uuid).Scan(&intakeJob); err != nil {
		t.Fatal(err)
	}
	if got, err := st.PrepareMaintenance(ctx, uuid, "write", "session", "alice"); err != nil || got != intakeJob {
		t.Fatalf("prepare reused job = %d, %v; want %d", got, err, intakeJob)
	}
	for _, deleted := range []bool{false, true} {
		_, err = pool.Exec(ctx, `UPDATE file_metadata SET missing_rounds=2,
		 updated_at='2020-01-01', attributes='{"keep":true}', is_deleted=$1`, deleted)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.ReserveMeta(ctx, "~alice/note.txt"); !errors.Is(err, manager.ErrKeyExists) {
			t.Fatalf("conflict = %v", err)
		}
		var intact bool
		err = pool.QueryRow(ctx, `SELECT uuid=$1 AND missing_rounds=2 AND updated_at='2020-01-01'
		 AND attributes='{"keep":true}' AND is_deleted=$2 FROM file_metadata`, uuid, deleted).Scan(&intact)
		if err != nil || !intact {
			t.Fatalf("old metadata changed: %v", err)
		}
	}
	if _, err := a.ReserveMeta(ctx, "~bob/note.txt"); err != nil {
		t.Fatal("separate owner path rejected", err)
	}
	results := make(chan error, 12)
	for i := 0; i < 12; i++ {
		go func() {
			_, err := a.ReserveMeta(ctx, "~alice/concurrent.txt")
			results <- err
		}()
	}
	winners := 0
	for i := 0; i < 12; i++ {
		if err := <-results; err == nil {
			winners++
		} else if !errors.Is(err, manager.ErrKeyExists) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("reservation winners = %d", winners)
	}
	failedUUID, err := a.ReserveMeta(ctx, "retry.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ArchiveFailedIntake(ctx, "retry.txt", failedUUID); err != nil {
		t.Fatal(err)
	}
	nextUUID, err := a.ReserveMeta(ctx, "retry.txt")
	if err != nil || nextUUID == failedUUID {
		t.Fatalf("retry uuid=%s err=%v", nextUUID, err)
	}
	if err := a.ArchiveFailedIntake(ctx, "retry.txt", failedUUID); err == nil {
		t.Fatal("stale recovery must not move new reservation")
	}
	if err := a.CreateDirectory(ctx, "~alice"); err != nil {
		t.Fatal(err)
	}
	d, err := a.DirectoryByPath(ctx, "~alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.LinkDirectoryFile(ctx, d.UUID, uuid, "note.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE file_metadata SET is_deleted=false WHERE uuid=$1`, uuid); err != nil {
		t.Fatal(err)
	}
	items, err := a.DirectoryEntries(ctx, d.UUID)
	if err != nil || len(items) < 1 {
		t.Fatalf("entries=%v err=%v", items, err)
	}
	atomicCtx := manager.WithDirectoryIntake(ctx, d.UUID, "same.txt")
	newID, err := a.ReserveMeta(atomicCtx, "~alice/atomic.txt")
	if err != nil {
		t.Fatal(err)
	}
	var linked, private bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM directory_files WHERE file_uuid=$1 AND parent_uuid=$2),EXISTS(SELECT 1 FROM file_metadata WHERE uuid=$1 AND owner_id='alice' AND visibility='private')`, newID, d.UUID).Scan(&linked, &private); err != nil || !linked || !private {
		t.Fatalf("linked=%v private=%v err=%v", linked, private, err)
	}
	items, err = a.DirectoryEntries(ctx, d.UUID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.UUID == newID {
			t.Fatal("reserved file exposed")
		}
	}
	if err := a.CompleteIntake(ctx, "~alice/atomic.txt", newID); err != nil {
		t.Fatal(err)
	}
	if jobs, err := st.PendingMaintenance(ctx, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("claimed fresh intake = %+v, %v", jobs, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE metadata_maintenance_jobs SET updated_at=NOW()-INTERVAL '2 minutes' WHERE uuid=$1`, newID); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.PendingMaintenance(ctx, 10)
	if err != nil || len(jobs) != 1 || jobs[0].UUID != newID || jobs[0].Kind != "intake" {
		t.Fatalf("claimed overdue intake = %+v, %v", jobs, err)
	}
	if err := st.RecoverMaintenanceClaims(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, err = st.PendingMaintenance(ctx, 10)
	if err != nil || len(jobs) != 2 || jobs[1].UUID != newID || jobs[1].Kind != "intake" {
		t.Fatalf("recovered jobs = %+v, %v", jobs, err)
	}
	if err := a.CreateDirectory(ctx, "~alice/dest"); err != nil {
		t.Fatal(err)
	}
	dest, err := a.DirectoryByPath(ctx, "~alice/dest")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.MoveMeta(ctx, "~alice/atomic.txt", "~alice/dest/moved.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.MoveMeta(ctx, "~alice/dest/moved.txt", "~alice/dest/moved.md"); err != nil {
		t.Fatal(err)
	}
	if pending, err := a.IsIntakePending(ctx, newID); err != nil || !pending {
		t.Fatalf("move pending=%v err=%v", pending, err)
	}
	moves, err := a.ListPendingMoves(ctx)
	if err != nil || len(moves) != 1 || moves[0].From != "~alice/dest/moved.txt" || moves[0].To != "~alice/dest/moved.md" {
		t.Fatalf("moves=%+v err=%v", moves, err)
	}
	if err := a.CompleteMove(ctx, newID, "~alice/dest/moved.md"); err != nil {
		t.Fatal(err)
	}
	if pending, err := a.IsIntakePending(ctx, newID); err != nil || pending {
		t.Fatalf("completed move pending=%v err=%v", pending, err)
	}
	items, err = a.DirectoryEntries(ctx, d.UUID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.UUID == newID {
			t.Fatal("moved file still in source directory")
		}
	}
	items, err = a.DirectoryEntries(ctx, dest.UUID)
	if err != nil || len(items) != 1 || items[0].UUID != newID || items[0].Name != "moved.md" {
		t.Fatalf("destination=%v err=%v", items, err)
	}
	if _, err := a.MoveUUID(ctx, newID, "~alice/uuid.bin", d.UUID, "display.bin"); err != nil {
		t.Fatal(err)
	}
	moves, err = a.ListPendingMoves(ctx)
	if err != nil || len(moves) != 1 || moves[0].ParentUUID != d.UUID || moves[0].Name != "display.bin" {
		t.Fatalf("uuid moves=%v err=%v", moves, err)
	}
	items, err = a.DirectoryEntries(ctx, d.UUID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.UUID == newID {
			t.Fatal("pending move exposed")
		}
	}
	if err := a.CompleteMove(ctx, newID, "~alice/uuid.bin"); err != nil {
		t.Fatal(err)
	}
	copyCtx := manager.WithDirectoryCopy(manager.WithDirectoryIntake(ctx, dest.UUID, "copy.bin"), newID)
	copyID, err := a.ReserveMeta(copyCtx, "~alice/dest/copy.bin")
	if err != nil {
		t.Fatal(err)
	}
	var sourcePath, owner string
	if err := pool.QueryRow(ctx, `SELECT copied_from,owner_id FROM file_metadata WHERE uuid=$1`, copyID).Scan(&sourcePath, &owner); err != nil || sourcePath != "~alice/uuid.bin" || owner != "alice" {
		t.Fatalf("copy path=%s owner=%s err=%v", sourcePath, owner, err)
	}
	badCtx := manager.WithDirectoryCopy(manager.WithDirectoryIntake(ctx, dest.UUID, "bad.bin"), "00000000-0000-0000-0000-000000000000")
	if _, err := a.ReserveMeta(badCtx, "~alice/dest/bad.bin"); err == nil {
		t.Fatal("missing copy source accepted")
	}
	var remains bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM file_metadata WHERE file_path='~alice/dest/bad.bin')`).Scan(&remains); err != nil || remains {
		t.Fatalf("failed copy reserved=%v err=%v", remains, err)
	}
}
