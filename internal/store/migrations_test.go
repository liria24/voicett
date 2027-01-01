package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

type tableColumnSpec struct {
	Name      string
	Type      string
	NotNull   int
	DfltValue string
	PK        int
}

type foreignKeySpec struct {
	Table    string
	From     string
	To       string
	OnUpdate string
	OnDelete string
}

type dbSchemaSnapshot struct {
	Tables      []string
	Columns     map[string][]tableColumnSpec
	ForeignKeys map[string][]foreignKeySpec
	Indexes     map[string]string
}

var multiSpaceRe = regexp.MustCompile(`\s+`)

func normalizeSQL(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ";")
	s = multiSpaceRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "( ", "(")
	s = strings.ReplaceAll(s, " )", ")")
	return s
}

func captureSQLiteSchema(t *testing.T, ctx context.Context, db *sql.DB) dbSchemaSnapshot {
	t.Helper()

	snap := dbSchemaSnapshot{
		Columns:     make(map[string][]tableColumnSpec),
		ForeignKeys: make(map[string][]foreignKeySpec),
		Indexes:     make(map[string]string),
	}

	rows, err := db.QueryContext(ctx, `SELECT type, name, COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name;`)
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	defer rows.Close()

	for rows.Next() {
		var typ, name, def string
		if err := rows.Scan(&typ, &name, &def); err != nil {
			t.Fatalf("scan sqlite_master: %v", err)
		}
		switch typ {
		case "table":
			snap.Tables = append(snap.Tables, name)
		case "index":
			snap.Indexes[name] = normalizeSQL(def)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate sqlite_master: %v", err)
	}
	slices.Sort(snap.Tables)

	for _, tbl := range snap.Tables {
		cRows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%q);`, tbl))
		if err != nil {
			t.Fatalf("PRAGMA table_info(%s): %v", tbl, err)
		}
		var cols []tableColumnSpec
		for cRows.Next() {
			var (
				cid     int
				spec    tableColumnSpec
				dfltRaw sql.NullString
			)
			if err := cRows.Scan(&cid, &spec.Name, &spec.Type, &spec.NotNull, &dfltRaw, &spec.PK); err != nil {
				_ = cRows.Close()
				t.Fatalf("scan table_info(%s): %v", tbl, err)
			}
			spec.DfltValue = dfltRaw.String
			cols = append(cols, spec)
		}
		_ = cRows.Close()
		snap.Columns[tbl] = cols

		fkRows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA foreign_key_list(%q);`, tbl))
		if err != nil {
			t.Fatalf("PRAGMA foreign_key_list(%s): %v", tbl, err)
		}
		var fks []foreignKeySpec
		for fkRows.Next() {
			var (
				id, seq int
				fk      foreignKeySpec
				match   string
			)
			if err := fkRows.Scan(&id, &seq, &fk.Table, &fk.From, &fk.To, &fk.OnUpdate, &fk.OnDelete, &match); err != nil {
				_ = fkRows.Close()
				t.Fatalf("scan foreign_key_list(%s): %v", tbl, err)
			}
			fks = append(fks, fk)
		}
		_ = fkRows.Close()
		snap.ForeignKeys[tbl] = fks
	}
	return snap
}

func applyMigrationsUpTo(t *testing.T, ctx context.Context, db *sql.DB, migrations []migration, maxVersion int) {
	t.Helper()
	var subset []migration
	for _, m := range migrations {
		if m.version <= maxVersion {
			subset = append(subset, m)
		}
	}
	if err := applyMigrations(ctx, db, subset); err != nil {
		t.Fatalf("applyMigrations up to v%d: %v", maxVersion, err)
	}
}

func TestMigrationStepByStepDataPreservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("main_v1_to_v5_adds_locale_and_backfills_guild_changelog_state", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		db, err := sql.Open("sqlite", filepath.Join(dir, "voicett.db"))
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		defer func() { _ = db.Close() }()

		applyMigrationsUpTo(t, ctx, db, mainMigrations, 2)
		now := time.Now().Unix()
		if _, err := db.ExecContext(ctx, `INSERT INTO guild_settings (guild_id, updated_at) VALUES ('g-settings', ?);`, now); err != nil {
			t.Fatalf("seed guild_settings: %v", err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO guild_usage_daily (day_utc, guild_id, requests) VALUES ('2026-01-01', 'g-usage', 5);`); err != nil {
			t.Fatalf("seed guild_usage_daily: %v", err)
		}

		applyMigrationsUpTo(t, ctx, db, mainMigrations, 5)

		var locale string
		if err := db.QueryRowContext(ctx, `SELECT locale FROM guild_settings WHERE guild_id = 'g-settings';`).Scan(&locale); err != nil {
			t.Fatalf("select locale: %v", err)
		}
		if locale != "" {
			t.Fatalf("expected default empty locale after v5 migration, got %q", locale)
		}

		var cnt int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM guild_changelog_state WHERE guild_id IN ('g-settings', 'g-usage');`).Scan(&cnt); err != nil {
			t.Fatalf("count guild_changelog_state: %v", err)
		}
		if cnt != 2 {
			t.Fatalf("expected both existing guilds backfilled in guild_changelog_state, got %d", cnt)
		}
	})

	t.Run("main_v5_to_v8_backfills_categories_json_and_creates_official_server_settings", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		db, err := sql.Open("sqlite", filepath.Join(dir, "voicett.db"))
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		defer func() { _ = db.Close() }()

		applyMigrationsUpTo(t, ctx, db, mainMigrations, 5)
		now := time.Now().Unix()
		if _, err := db.ExecContext(ctx,
			`INSERT INTO changelog_entries (slug, version, category, status, title_ja, summary_ja, created_at, updated_at)
			 VALUES ('v1-fix', 'v1.0.1', 'fix', 'published', '修正', '概要', ?, ?);`, now, now); err != nil {
			t.Fatalf("seed v5 changelog_entries: %v", err)
		}

		applyMigrationsUpTo(t, ctx, db, mainMigrations, 8)

		var catsJSON string
		if err := db.QueryRowContext(ctx, `SELECT categories_json FROM changelog_entries WHERE slug = 'v1-fix';`).Scan(&catsJSON); err != nil {
			t.Fatalf("select categories_json: %v", err)
		}
		if catsJSON != `["fix"]` {
			t.Fatalf("expected categories_json backfilled to [\"fix\"], got %q", catsJSON)
		}

		var tbl string
		if err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'official_server_settings';`).Scan(&tbl); err != nil {
			t.Fatalf("expected official_server_settings table after v8: %v", err)
		}
	})

	t.Run("audio_cache_v1_to_v2_upgrades_covering_indexes_and_preserves_rows", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		db, err := sql.Open("sqlite", filepath.Join(dir, "audio_cache.db"))
		if err != nil {
			t.Fatalf("sql.Open: %v", err)
		}
		defer func() { _ = db.Close() }()

		applyMigrationsUpTo(t, ctx, db, audioCacheMigrations, 1)
		now := time.Now().Unix()
		if _, err := db.ExecContext(ctx,
			`INSERT INTO audio_cache (cache_key, provider, style_id, speed_scale, text_hash, opus_blob, byte_size, last_accessed_at, created_at)
			 VALUES ('k1', 'voicevox', 3, 1.0, 'h1', X'010203', 3, ?, ?);`, now, now); err != nil {
			t.Fatalf("seed v1 audio_cache: %v", err)
		}

		applyMigrationsUpTo(t, ctx, db, audioCacheMigrations, 2)

		var blob []byte
		if err := db.QueryRowContext(ctx, `SELECT opus_blob FROM audio_cache WHERE cache_key = 'k1';`).Scan(&blob); err != nil {
			t.Fatalf("read row after v2: %v", err)
		}
		if len(blob) != 3 {
			t.Fatalf("expected preserved 3-byte blob, got %d", len(blob))
		}
		var lfuSQL string
		if err := db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_audio_cache_seg_lfu';`).Scan(&lfuSQL); err != nil {
			t.Fatalf("lookup idx_audio_cache_seg_lfu: %v", err)
		}
		if !strings.Contains(lfuSQL, "byte_size") || !strings.Contains(lfuSQL, "score_updated_at") {
			t.Fatalf("expected covering columns in idx_audio_cache_seg_lfu, got %q", lfuSQL)
		}
	})
}

func TestFreshVsStepByStepSchemaEquivalenceContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Fresh DB via store.Open.
	freshDir := t.TempDir()
	freshStore, err := Open(ctx, freshDir)
	if err != nil {
		t.Fatalf("Open fresh: %v", err)
	}
	defer func() { _ = freshStore.Close(context.Background()) }()

	freshMain := captureSQLiteSchema(t, ctx, freshStore.MainReader())
	freshCache := captureSQLiteSchema(t, ctx, freshStore.cache.reader)

	// 2. Step-by-step migrated DB (applying each migration individually across separate transactions/opens).
	stepDir := t.TempDir()
	mainDB, err := sql.Open("sqlite", filepath.Join(stepDir, "voicett.db"))
	if err != nil {
		t.Fatalf("sql.Open step voicett.db: %v", err)
	}
	for _, m := range mainMigrations {
		applyMigrationsUpTo(t, ctx, mainDB, mainMigrations, m.version)
	}
	_ = mainDB.Close()

	cacheDB, err := sql.Open("sqlite", filepath.Join(stepDir, "audio_cache.db"))
	if err != nil {
		t.Fatalf("sql.Open step audio_cache.db: %v", err)
	}
	for _, m := range audioCacheMigrations {
		applyMigrationsUpTo(t, ctx, cacheDB, audioCacheMigrations, m.version)
	}
	_ = cacheDB.Close()

	stepStore, err := Open(ctx, stepDir)
	if err != nil {
		t.Fatalf("Open step-migrated: %v", err)
	}
	defer func() { _ = stepStore.Close(context.Background()) }()

	stepMain := captureSQLiteSchema(t, ctx, stepStore.MainReader())
	stepCache := captureSQLiteSchema(t, ctx, stepStore.cache.reader)

	if !reflect.DeepEqual(freshMain, stepMain) {
		t.Fatalf("voicett.db schema mismatch between fresh and step-by-step migration:\nfresh=%+v\nstep=%+v", freshMain, stepMain)
	}
	if !reflect.DeepEqual(freshCache, stepCache) {
		t.Fatalf("audio_cache.db schema mismatch between fresh and step-by-step migration:\nfresh=%+v\nstep=%+v", freshCache, stepCache)
	}
}

func TestMigrationV8ToV9PreservesDiscordDataAndSupportsDualRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	mainPath := filepath.Join(dir, "voicett.db")
	db, err := sql.Open("sqlite", mainPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	v8Migrations := mainMigrations[:8]
	if err := applyMigrations(ctx, db, v8Migrations); err != nil {
		_ = db.Close()
		t.Fatalf("apply v8 migrations: %v", err)
	}
	now := time.Unix(1750000000, 0).UTC().Unix()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO guild_settings (guild_id, default_provider, default_voice_id, style_id, speed_scale, volume_percent, max_chars, locale, updated_at)
		 VALUES ('123456', 'openjtalk', 'takumi_happy', 8, 1.1, 85, 80, 'ja', ?);`, now); err != nil {
		_ = db.Close()
		t.Fatalf("seed v8 guild_settings: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO user_prefs (guild_id, user_id, provider, voice_id, style_id, speed_scale, pitch_scale, is_auto, updated_at)
		 VALUES ('123456', 'u42', 'voicevox', '', 14, 1.2, 0.05, 0, ?);`, now); err != nil {
		_ = db.Close()
		t.Fatalf("seed v8 user_prefs: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO dict_entries (guild_id, pattern, is_regex, replacement, priority, created_by, updated_at)
		 VALUES ('123456', 'gg', 0, 'グッドゲーム', 100, 'u42', ?);`, now); err != nil {
		_ = db.Close()
		t.Fatalf("seed v8 dict_entries: %v", err)
	}
	_ = db.Close()

	st, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open upgraded v9 store: %v", err)
	}
	defer func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = st.Close(cCtx)
	}()

	var ver int
	expectedVer := mainMigrations[len(mainMigrations)-1].version
	if err := st.MainReader().QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations;`).Scan(&ver); err != nil || ver != expectedVer {
		t.Fatalf("expected upgraded schema version %d, got %d err=%v", expectedVer, ver, err)
	}

	ws, found, err := st.GetWorkspace(ctx, DiscordWorkspaceID("123456"))
	if err != nil || !found {
		t.Fatalf("Dual-Read GetWorkspace(discord:123456) failed: found=%v err=%v", found, err)
	}
	if ws.Kind != WorkspaceKindDiscordGuild || ws.DefaultProvider != "openjtalk" || ws.DefaultStyleID != 8 || ws.VolumePercent != 85 {
		t.Fatalf("unexpected Dual-Read workspace: %+v", ws)
	}

	pref, err := st.ResolveActorVoicePref(ctx, DiscordWorkspaceID("123456"), "discord", "u42")
	if err != nil || pref == nil || pref.StyleID != 14 || pref.Provider != "voicevox" {
		t.Fatalf("unexpected Dual-Read actor pref: %+v err=%v", pref, err)
	}

	dicts, err := st.ListWorkspaceDictEntries(ctx, DiscordWorkspaceID("123456"))
	if err != nil || len(dicts) != 1 || dicts[0].Pattern != "gg" || dicts[0].Replacement != "グッドゲーム" {
		t.Fatalf("unexpected Dual-Read dict entries: %+v err=%v", dicts, err)
	}
}

func TestMigrationV9ToV10OrphanCleanupDedupAndCascade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "voicett.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin v9 seed tx: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, m := range mainMigrations {
		if m.version >= 10 {
			break
		}
		for _, stmt := range m.stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				_ = tx.Rollback()
				t.Fatalf("apply v%d: %v", m.version, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?);`, m.version, time.Now().Unix()); err != nil {
			_ = tx.Rollback()
			t.Fatalf("record v%d: %v", m.version, err)
		}
	}

	now := time.Now().Unix()
	for _, wsID := range []string{"ws_valid_old", "ws_valid_new"} {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO workspaces (workspace_id, kind, owner_account_id, updated_at) VALUES (?, 'stream_channel', 'acct-1', ?);`,
			wsID, now,
		); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert workspace %s: %v", wsID, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO workspace_bindings (workspace_id, platform, external_id, role, enabled, config_json, updated_at) VALUES
		 ('ws_valid_old', 'twitch', '777', 'source', 1, '{}', ?),
		 ('ws_orphan',    'twitch', '777', 'source', 1, '{}', ?),
		 ('ws_valid_old', 'youtube', 'UCdup', 'source', 1, '{}', ?),
		 ('ws_valid_new', 'youtube', 'UCdup', 'source', 1, '{}', ?);`,
		now-100, now+500, now-200, now-10,
	); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert v9 bindings: %v", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO stream_sessions (session_id, workspace_id, obs_token_hash, caption_enabled, updated_at) VALUES
		 ('sess_valid',  'ws_valid_old', 'hash_valid',  1, ?),
		 ('sess_orphan', 'ws_orphan',    'hash_orphan', 1, ?);`,
		now, now,
	); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert v9 stream_sessions: %v", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO workspace_dict_entries (workspace_id, pattern, replacement, is_regex, priority, updated_at) VALUES
		 ('ws_valid_old', 'foo', 'ふー', 0, 100, ?),
		 ('ws_orphan',    'bar', 'ばー', 0, 100, ?);`,
		now, now,
	); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert v9 dict entries: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit v9 seed tx: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v9 db: %v", err)
	}

	st, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("store.Open v9->v10: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	if ss, err := st.GetStreamSessionByTokenHash(ctx, "hash_orphan"); err != nil || ss != nil {
		t.Fatalf("expected orphaned stream_session purged, got ss=%+v err=%v", ss, err)
	}
	if ss, err := st.GetStreamSessionByTokenHash(ctx, "hash_valid"); err != nil || ss == nil {
		t.Fatalf("expected valid stream_session preserved, got ss=%+v err=%v", ss, err)
	}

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

	_, dupErr := st.main.writer.ExecContext(ctx,
		`INSERT INTO workspace_bindings (workspace_id, platform, external_id, role, enabled, config_json, updated_at)
		 VALUES ('ws_valid_new', 'twitch', '777', 'source', 1, '{}', ?);`,
		now,
	)
	if dupErr == nil {
		t.Fatal("expected idx_workspace_bindings_active_source to reject duplicate active source binding")
	}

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

func TestMigrationV12WorkspaceNameDefaultAndUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "voicett.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin v11 seed tx: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, m := range mainMigrations {
		if m.version >= 12 {
			break
		}
		for _, stmt := range m.stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				_ = tx.Rollback()
				t.Fatalf("apply v%d: %v", m.version, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?);`, m.version, time.Now().Unix()); err != nil {
			_ = tx.Rollback()
			t.Fatalf("record v%d: %v", m.version, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO workspaces (workspace_id, kind, owner_account_id, updated_at) VALUES ('ws_v11_existing', 'stream_channel', 'acct_v12', ?);`,
		time.Now().Unix(),
	); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert v11 workspace: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit v11 seed tx: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v11 db: %v", err)
	}

	st, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("store.Open v11->v12: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	existing, found, err := st.GetWorkspace(ctx, "ws_v11_existing")
	if err != nil || !found || existing.Name != "" {
		t.Fatalf("expected existing v11 workspace to default name='', got %+v found=%v err=%v", existing, found, err)
	}

	ws := Workspace{
		WorkspaceID:     "ws_v12_test",
		Name:            "雑談配信",
		Kind:            WorkspaceKindStreamChannel,
		OwnerAccountID:  "acct_v12",
		DefaultProvider: "voicevox",
		DefaultVoiceID:  "mei_normal",
		DefaultStyleID:  3,
		SpeedScale:      1.15,
		VolumePercent:   100,
		MaxChars:        60,
		Locale:          "ja",
		PolicyJSON:      "{}",
	}
	if err := st.CreateWorkspaceAtomic(ctx, ws, 10); err != nil {
		t.Fatalf("CreateWorkspaceAtomic: %v", err)
	}
	got, found, err := st.GetWorkspace(ctx, ws.WorkspaceID)
	if err != nil || !found || got.Name != "雑談配信" {
		t.Fatalf("GetWorkspace after create: %+v found=%v err=%v", got, found, err)
	}
	got.Name = "ゲーム配信"
	if err := st.UpdateWorkspaceAtomic(ctx, "acct_v12", got); err != nil {
		t.Fatalf("UpdateWorkspaceAtomic: %v", err)
	}
	updated, found, err := st.GetWorkspace(ctx, ws.WorkspaceID)
	if err != nil || !found || updated.Name != "ゲーム配信" {
		t.Fatalf("GetWorkspace after update: %+v found=%v err=%v", updated, found, err)
	}
}
