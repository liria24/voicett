package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// GO-03: Verify upgrading a v9 database containing orphaned rows and duplicate active source bindings:
// (1) purges orphans BEFORE deduplicating active sources so an orphaned binding cannot disable a live owner's binding,
// (2) deduplicates remaining duplicate active source bindings keeping the newest,
// (3) installs idx_workspace_bindings_active_source preventing duplicate active source inserts, and
// (4) cascades DELETE FROM workspaces to workspace_bindings, stream_sessions, and workspace_dict_entries.
func TestMigrationV9ToV10OrphanCleanupDedupAndCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "voicett.db")

	// Bootstrap a v9-only database before running store.Open (which applies v10).
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, m := range mainMigrations {
		if m.version >= 10 {
			break
		}
		for _, stmt := range m.stmts {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("apply v%d: %v", m.version, err)
			}
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?);`, m.version, time.Now().Unix()); err != nil {
			t.Fatalf("record v%d: %v", m.version, err)
		}
	}

	now := time.Now().Unix()
	// Insert two real workspaces (ws_valid_old, ws_valid_new) and leave "ws_orphan" absent.
	for _, wsID := range []string{"ws_valid_old", "ws_valid_new"} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO workspaces (workspace_id, kind, owner_account_id, updated_at) VALUES (?, 'stream_channel', 'acct-1', ?);`,
			wsID, now,
		); err != nil {
			t.Fatalf("insert workspace %s: %v", wsID, err)
		}
	}
	// Orphaned binding has a NEWER timestamp than ws_valid_old for twitch:777 — must be dropped FIRST
	// so ws_valid_old's valid binding stays enabled=1.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO workspace_bindings (workspace_id, platform, external_id, role, enabled, config_json, updated_at) VALUES
		 ('ws_valid_old', 'twitch', '777', 'source', 1, '{}', ?),
		 ('ws_orphan',    'twitch', '777', 'source', 1, '{}', ?),
		 ('ws_valid_old', 'youtube', 'UCdup', 'source', 1, '{}', ?),
		 ('ws_valid_new', 'youtube', 'UCdup', 'source', 1, '{}', ?);`,
		now-100, now+500, now-200, now-10,
	); err != nil {
		t.Fatalf("insert v9 bindings: %v", err)
	}
	// Orphaned + valid stream_sessions and workspace_dict_entries.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO stream_sessions (session_id, workspace_id, obs_token_hash, caption_enabled, updated_at) VALUES
		 ('sess_valid',  'ws_valid_old', 'hash_valid',  1, ?),
		 ('sess_orphan', 'ws_orphan',    'hash_orphan', 1, ?);`,
		now, now,
	); err != nil {
		t.Fatalf("insert v9 stream_sessions: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO workspace_dict_entries (workspace_id, pattern, replacement, is_regex, priority, updated_at) VALUES
		 ('ws_valid_old', 'foo', 'ふー', 0, 100, ?),
		 ('ws_orphan',    'bar', 'ばー', 0, 100, ?);`,
		now, now,
	); err != nil {
		t.Fatalf("insert v9 dict entries: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v9 db: %v", err)
	}

	// Now open via store.Open to run migration v10.
	st, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("store.Open v9->v10: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	// 1. Orphaned stream session must be purged; valid session remains.
	if ss, err := st.GetStreamSessionByTokenHash(ctx, "hash_orphan"); err != nil || ss != nil {
		t.Fatalf("expected orphaned stream_session purged, got ss=%+v err=%v", ss, err)
	}
	if ss, err := st.GetStreamSessionByTokenHash(ctx, "hash_valid"); err != nil || ss == nil {
		t.Fatalf("expected valid stream_session preserved, got ss=%+v err=%v", ss, err)
	}

	// 2. ws_valid_old's twitch:777 binding MUST remain enabled=1 (orphan with newer timestamp was purged first).
	oldBindings, err := st.ListWorkspaceBindings(ctx, "ws_valid_old")
	if err != nil {
		t.Fatalf("ListWorkspaceBindings(ws_valid_old): %v", err)
	}
	var twitch777Enabled, ytOldEnabled bool
	for _, b := range oldBindings {
		if b.Platform == "twitch" && b.ExternalID == "777" {
			twitch777Enabled = b.Enabled
		}
		if b.Platform == "youtube" && b.ExternalID == "UCdup" {
			ytOldEnabled = b.Enabled
		}
	}
	if !twitch777Enabled {
		t.Fatal("expected ws_valid_old twitch:777 to remain enabled=1 after orphan purge")
	}
	if ytOldEnabled {
		t.Fatal("expected older duplicate ws_valid_old youtube:UCdup to be disabled=0")
	}

	newBindings, err := st.ListWorkspaceBindings(ctx, "ws_valid_new")
	if err != nil {
		t.Fatalf("ListWorkspaceBindings(ws_valid_new): %v", err)
	}
	if len(newBindings) != 1 || !newBindings[0].Enabled || newBindings[0].ExternalID != "UCdup" {
		t.Fatalf("expected newer duplicate ws_valid_new youtube:UCdup to remain enabled=1, got %+v", newBindings)
	}

	// 3. Partial unique index rejects duplicate active source insert directly at SQLite level.
	_, dupErr := st.main.writer.ExecContext(ctx,
		`INSERT INTO workspace_bindings (workspace_id, platform, external_id, role, enabled, config_json, updated_at)
		 VALUES ('ws_valid_new', 'twitch', '777', 'source', 1, '{}', ?);`,
		now,
	)
	if dupErr == nil {
		t.Fatal("expected idx_workspace_bindings_active_source to reject duplicate active source binding")
	}

	// 4. Deleting ws_valid_old cascades to stream_sessions, workspace_bindings, and workspace_dict_entries.
	if _, err := st.main.writer.ExecContext(ctx, `DELETE FROM workspaces WHERE workspace_id = 'ws_valid_old';`); err != nil {
		t.Fatalf("delete ws_valid_old: %v", err)
	}
	if ss, err := st.GetStreamSessionByTokenHash(ctx, "hash_valid"); err != nil || ss != nil {
		t.Fatalf("expected ON DELETE CASCADE to remove sess_valid, got ss=%+v err=%v", ss, err)
	}
	if dict, err := st.ListWorkspaceDictEntries(ctx, "ws_valid_old"); err != nil || len(dict) != 0 {
		t.Fatalf("expected ON DELETE CASCADE to remove dict entries, got len=%d err=%v", len(dict), err)
	}
}

// GO-03: Verify atomic Studio store methods enforce ownership, quotas, and active-source conflicts inside IMMEDIATE tx.
func TestWorkspaceAtomicOperationsOwnershipQuotaAndConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	now := time.Now().UTC()
	// CreateWorkspaceAtomic enforces maxPerOwner.
	if err := st.CreateWorkspaceAtomic(ctx, Workspace{WorkspaceID: "ws_a1", Kind: "stream_channel", OwnerAccountID: "owner-a", UpdatedAt: now}, 1); err != nil {
		t.Fatalf("CreateWorkspaceAtomic A1: %v", err)
	}
	if err := st.CreateWorkspaceAtomic(ctx, Workspace{WorkspaceID: "ws_a2", Kind: "stream_channel", OwnerAccountID: "owner-a", UpdatedAt: now}, 1); !errors.Is(err, ErrWorkspaceQuotaExceeded) {
		t.Fatalf("expected ErrWorkspaceQuotaExceeded for second workspace, got %v", err)
	}
	if err := st.CreateWorkspaceAtomic(ctx, Workspace{WorkspaceID: "ws_b1", Kind: "stream_channel", OwnerAccountID: "owner-b", UpdatedAt: now}, 2); err != nil {
		t.Fatalf("CreateWorkspaceAtomic B1: %v", err)
	}

	// UpdateWorkspaceAtomic rejects non-owner and missing workspace.
	if err := st.UpdateWorkspaceAtomic(ctx, "owner-b", Workspace{WorkspaceID: "ws_a1", DefaultProvider: "chibi", UpdatedAt: now}); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden on cross-owner update, got %v", err)
	}
	if err := st.UpdateWorkspaceAtomic(ctx, "owner-a", Workspace{WorkspaceID: "ws_missing", DefaultProvider: "chibi", UpdatedAt: now}); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("expected ErrWorkspaceNotFound on missing workspace update, got %v", err)
	}

	// CreateStreamSessionAtomic enforces ownership and per-workspace quota.
	if err := st.CreateStreamSessionAtomic(ctx, "owner-a", StreamSession{SessionID: "s1", WorkspaceID: "ws_a1", OBSTokenHash: "h1", UpdatedAt: now}, 1); err != nil {
		t.Fatalf("CreateStreamSessionAtomic s1: %v", err)
	}
	if err := st.CreateStreamSessionAtomic(ctx, "owner-a", StreamSession{SessionID: "s2", WorkspaceID: "ws_a1", OBSTokenHash: "h2", UpdatedAt: now}, 1); !errors.Is(err, ErrWorkspaceQuotaExceeded) {
		t.Fatalf("expected ErrWorkspaceQuotaExceeded for second session, got %v", err)
	}
	if err := st.CreateStreamSessionAtomic(ctx, "owner-b", StreamSession{SessionID: "s3", WorkspaceID: "ws_a1", OBSTokenHash: "h3", UpdatedAt: now}, 5); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for cross-owner session, got %v", err)
	}

	// UpsertWorkspaceBindingAtomic rejects cross-owner active source conflict (ErrWorkspaceForbidden)
	// and same-owner duplicate workspace conflict (ErrWorkspaceConflict).
	if _, err := st.UpsertWorkspaceBindingAtomic(ctx, "owner-a", WorkspaceBinding{
		WorkspaceID: "ws_a1", Platform: "twitch", ExternalID: "chan-999", Role: "source", Enabled: true, UpdatedAt: now,
	}, 5, nil); err != nil {
		t.Fatalf("UpsertWorkspaceBindingAtomic A1: %v", err)
	}
	if _, err := st.UpsertWorkspaceBindingAtomic(ctx, "owner-b", WorkspaceBinding{
		WorkspaceID: "ws_b1", Platform: "twitch", ExternalID: "chan-999", Role: "source", Enabled: true, UpdatedAt: now,
	}, 5, nil); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden on cross-owner active source hijack, got %v", err)
	}

	if err := st.CreateWorkspaceAtomic(ctx, Workspace{WorkspaceID: "ws_a2", Kind: "stream_channel", OwnerAccountID: "owner-a", UpdatedAt: now}, 2); err != nil {
		t.Fatalf("CreateWorkspaceAtomic A2: %v", err)
	}
	if _, err := st.UpsertWorkspaceBindingAtomic(ctx, "owner-a", WorkspaceBinding{
		WorkspaceID: "ws_a2", Platform: "twitch", ExternalID: "chan-999", Role: "source", Enabled: true, UpdatedAt: now,
	}, 5, nil); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatalf("expected ErrWorkspaceConflict on same-owner duplicate active source, got %v", err)
	}

	// UpsertWorkspaceDictEntryAtomic enforces ownership and per-workspace quota while allowing updates.
	if _, err := st.UpsertWorkspaceDictEntryAtomic(ctx, "owner-a", WorkspaceDictEntry{
		WorkspaceID: "ws_a1", Pattern: "hello", Replacement: "はろー", Priority: 100, UpdatedAt: now,
	}, 1); err != nil {
		t.Fatalf("UpsertWorkspaceDictEntryAtomic insert: %v", err)
	}
	if _, err := st.UpsertWorkspaceDictEntryAtomic(ctx, "owner-a", WorkspaceDictEntry{
		WorkspaceID: "ws_a1", Pattern: "hello", Replacement: "ハロー", Priority: 100, UpdatedAt: now,
	}, 1); err != nil {
		t.Fatalf("UpsertWorkspaceDictEntryAtomic update existing at quota: %v", err)
	}
	if _, err := st.UpsertWorkspaceDictEntryAtomic(ctx, "owner-a", WorkspaceDictEntry{
		WorkspaceID: "ws_a1", Pattern: "world", Replacement: "わーるど", Priority: 100, UpdatedAt: now,
	}, 1); !errors.Is(err, ErrWorkspaceQuotaExceeded) {
		t.Fatalf("expected ErrWorkspaceQuotaExceeded on second dict entry, got %v", err)
	}

	// SEC-01: Empty ownerAccountID must fail closed with ErrWorkspaceForbidden on every *Atomic method.
	if err := st.UpdateWorkspaceAtomic(ctx, "", Workspace{WorkspaceID: "ws_a1", DefaultProvider: "chibi", UpdatedAt: now}); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for empty owner on UpdateWorkspaceAtomic, got %v", err)
	}
	if err := st.CreateStreamSessionAtomic(ctx, "", StreamSession{SessionID: "s_empty", WorkspaceID: "ws_a1", OBSTokenHash: "he", UpdatedAt: now}, 10); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for empty owner on CreateStreamSessionAtomic, got %v", err)
	}
	if _, err := st.UpsertWorkspaceBindingAtomic(ctx, "", WorkspaceBinding{
		WorkspaceID: "ws_a1", Platform: "twitch", ExternalID: "chan-empty", Role: "source", Enabled: true, UpdatedAt: now,
	}, 10, nil); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for empty owner on UpsertWorkspaceBindingAtomic, got %v", err)
	}
	if _, err := st.UpsertWorkspaceDictEntryAtomic(ctx, "", WorkspaceDictEntry{
		WorkspaceID: "ws_a1", Pattern: "empty", Replacement: "から", Priority: 100, UpdatedAt: now,
	}, 10); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for empty owner on UpsertWorkspaceDictEntryAtomic, got %v", err)
	}
}
