package sqllog

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

func TestRestoreSQLTypesAndEscaping(t *testing.T) {
	prep := "SELECT id, user_name, bio FROM t_user WHERE user_name = ? AND bio = ? AND created_at >= ? AND birth_date = ? AND updated_at <= ? AND age = ? AND balance = ? AND active = ? AND deleted_at = ? AND note = '?keep?'"
	params := "O'Reilly(String), hello, world (test)(String), 2026-01-02 03:04:05.123(Timestamp), 2000-05-06(Date), 2026-01-02T03:04:05(LocalDateTime), 28(Integer), 99.95(BigDecimal), true(Boolean), null"

	got := RestoreSQL(prep, params)
	wantSubstrs := []string{
		"user_name = 'O''Reilly'",
		"bio = 'hello, world (test)'",
		"created_at >= '2026-01-02 03:04:05.123'",
		"birth_date = '2000-05-06'",
		"updated_at <= '2026-01-02T03:04:05'",
		"age = 28",
		"balance = 99.95",
		"active = true",
		"deleted_at = NULL",
		"note = '?keep?'",
	}
	for _, want := range wantSubstrs {
		if !strings.Contains(got, want) {
			t.Errorf("restored SQL missing %q:\n%s", want, got)
		}
	}
}

func TestInterleavedMultiThreadStreamingPairing(t *testing.T) {
	mgr := NewManager()

	// Interleave two threads in the same session, split across arbitrary chunks!
	chunks := []string{
		"2026-01-01 10:00:00.001 DEBUG 100 --- [http-nio-8080-exec-1] c.e.m.UserMapper.selectById : ==>  Preparing: SELECT * FROM t_user WHERE id = ? AND status = ?\n",
		"2026-01-01 10:00:00.002 DEBUG 100 --- [http-nio-8080-exec-2] c.e.m.OrderMapper.updateStatus : ==>  Preparing: UPDATE t_order SET status = ? WHERE ",
		"id = ?\n2026-01-01 10:00:00.003 DEBUG 100 --- [http-nio-8080-exec-2] c.e.m.OrderMapper.updateStatus : ==> Parameters: PAID(String), 888(Long)\n",
		"2026-01-01 10:00:00.004 DEBUG 100 --- [http-nio-8080-exec-1] c.e.m.UserMapper.selectById : ==> Parameters: 42(Long), ACTIVE(String)\n",
		"2026-01-01 10:00:00.005 DEBUG 100 --- [http-nio-8080-exec-2] c.e.m.OrderMapper.updateStatus : <==    Updates: 1\n",
		"2026-01-01 10:00:00.006 DEBUG 100 --- [http-nio-8080-exec-1] c.e.m.UserMapper.selectById : <==      Total: 3\n",
	}

	for _, ch := range chunks {
		mgr.FeedOutput(pluginapi.RunOutputEvent{
			SessionID:  "run-1",
			ConfigName: "DemoApp",
			Stream:     pluginapi.RunOutputStreamStdout,
			Text:       ch,
		})
	}

	entries := mgr.Entries()
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(entries), entries)
	}

	// First committed entry was exec-2 (OrderMapper UPDATE).
	e0 := entries[0]
	if e0.Thread != "http-nio-8080-exec-2" || e0.StatementKind != "UPDATE" {
		t.Fatalf("entry 0 mismatch: %+v", e0)
	}
	if !strings.Contains(e0.RestoredSQL, "status = 'PAID'") || !strings.Contains(e0.RestoredSQL, "id = 888") {
		t.Fatalf("entry 0 SQL mismatch:\n%s", e0.RestoredSQL)
	}
	if e0.UpdateCount == nil || *e0.UpdateCount != 1 {
		t.Fatalf("entry 0 update count = %v, want 1", e0.UpdateCount)
	}

	// Second committed entry was exec-1 (UserMapper SELECT).
	e1 := entries[1]
	if e1.Thread != "http-nio-8080-exec-1" || e1.StatementKind != "SELECT" {
		t.Fatalf("entry 1 mismatch: %+v", e1)
	}
	if !strings.Contains(e1.RestoredSQL, "id = 42") || !strings.Contains(e1.RestoredSQL, "status = 'ACTIVE'") {
		t.Fatalf("entry 1 SQL mismatch:\n%s", e1.RestoredSQL)
	}
	if e1.RowCount == nil || *e1.RowCount != 3 {
		t.Fatalf("entry 1 row count = %v, want 3", e1.RowCount)
	}

	// Keyword filter & tool window rendering.
	mgr.SetFilter("t_order")
	filtered := mgr.Entries()
	if len(filtered) != 1 || filtered[0].ID != e0.ID {
		t.Fatalf("expected 1 filtered entry, got %d", len(filtered))
	}
	root := mgr.BuildToolWindowRoot("zh-Hans")
	if root.Type != pluginapi.NodeColumn || len(root.Children) < 4 {
		t.Fatalf("unexpected tool window tree: %+v", root)
	}
}

func TestParamListTruncationProtection(t *testing.T) {
	prep := "SELECT * FROM t_item WHERE id IN (?, ?, ?, ?, ?)"
	params := "1(Integer), 2(Integer), 3(Integer), 4(Integer), 5(Integer)"
	restored, truncated := RestoreSQLWithLimit(prep, params, 3)
	if !truncated {
		t.Fatal("expected truncated=true when maxParams=3 < 5 params")
	}
	if !strings.Contains(restored, "IN (1, 2, 3, ?, ?)") {
		t.Fatalf("unexpected truncated SQL:\n%s", restored)
	}
	if !strings.Contains(restored, "truncated") {
		t.Fatalf("expected truncation notice comment:\n%s", restored)
	}
}

func TestIngestBulkTextWithoutTrailingNewline(t *testing.T) {
	mgr := NewManager()
	added := mgr.IngestText("clipboard", "==>  Preparing: DELETE FROM t_log WHERE id = ?\n==> Parameters: 77(Long)")
	if len(added) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(added))
	}
	if !strings.Contains(added[0].RestoredSQL, "DELETE FROM t_log") || !strings.Contains(added[0].RestoredSQL, "id = 77") {
		t.Fatalf("unexpected SQL:\n%s", added[0].RestoredSQL)
	}
}
