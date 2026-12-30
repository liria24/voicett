package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestMigrationV8ToV9PreservesDiscordDataAndSupportsDualRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	// Construct a realistic v8 database before opening with v9 migrations.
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

	// Re-open with full v9 store.Open and verify additive migration + Dual-Read.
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

func TestStreamWorkspaceBindingsSessionsDictAndYouTubePTQuota(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	ctx := context.Background()

	// Default stream workspace uses voicevox and 1.15x speed.
	defWS, found, err := st.GetWorkspace(ctx, "ws_new")
	if err != nil || found {
		t.Fatalf("expected missing default workspace, found=%v err=%v", found, err)
	}
	if defWS.DefaultProvider != "voicevox" || defWS.SpeedScale != 1.15 || defWS.MaxChars != 60 {
		t.Fatalf("unexpected default stream workspace: %+v", defWS)
	}

	// Upsert workspace, binding, stream session, actor pref, and stream dict.
	ws := Workspace{
		WorkspaceID:     "ws_01test",
		Kind:            WorkspaceKindStreamChannel,
		OwnerAccountID:  "acct_broadcaster_1",
		DefaultProvider: "voicevox",
		DefaultStyleID:  3,
		SpeedScale:      1.15,
		VolumePercent:   80,
		MaxChars:        60,
		Locale:          "ja",
	}
	if err := st.UpsertWorkspace(ctx, ws); err != nil {
		t.Fatalf("UpsertWorkspace: %v", err)
	}
	owned, err := st.ListWorkspacesByOwner(ctx, "acct_broadcaster_1")
	if err != nil || len(owned) != 1 || owned[0].WorkspaceID != "ws_01test" {
		t.Fatalf("ListWorkspacesByOwner: %+v err=%v", owned, err)
	}

	binding, err := st.UpsertWorkspaceBinding(ctx, WorkspaceBinding{
		WorkspaceID: "ws_01test",
		Platform:    "twitch",
		ExternalID:  "tw_12345",
		Role:        "source",
		Enabled:     true,
	})
	if err != nil || binding.BindingID == 0 {
		t.Fatalf("UpsertWorkspaceBinding: %+v err=%v", binding, err)
	}
	foundBind, err := st.FindWorkspaceByBinding(ctx, "twitch", "tw_12345", "source")
	if err != nil || foundBind == nil || foundBind.WorkspaceID != "ws_01test" {
		t.Fatalf("FindWorkspaceByBinding: %+v err=%v", foundBind, err)
	}

	ss := StreamSession{
		SessionID:          "sess_01test",
		WorkspaceID:        "ws_01test",
		OBSTokenHash:       "deadbeef0123456789",
		Status:             StreamStatusIdle,
		SpeakerMode:        SpeakerModeFixed,
		CaptionEnabled:     true,
		CreditBadgeEnabled: true,
	}
	if err := st.UpsertStreamSession(ctx, ss); err != nil {
		t.Fatalf("UpsertStreamSession: %v", err)
	}
	byHash, err := st.GetStreamSessionByTokenHash(ctx, "deadbeef0123456789")
	if err != nil || byHash == nil || byHash.SessionID != "sess_01test" || !byHash.CaptionEnabled {
		t.Fatalf("GetStreamSessionByTokenHash: %+v err=%v", byHash, err)
	}

	savedDict, err := st.UpsertWorkspaceDictEntry(ctx, WorkspaceDictEntry{
		WorkspaceID: "ws_01test",
		Pattern:     "配信",
		Replacement: "はいしん",
		Priority:    200,
	})
	if err != nil || savedDict.EntryID == 0 {
		t.Fatalf("UpsertWorkspaceDictEntry: %+v err=%v", savedDict, err)
	}
	// Stream dict entries must NOT pollute Discord guild dict_entries table.
	if legacy, err := st.ListDictEntries(ctx, "ws_01test"); err != nil || len(legacy) != 0 {
		t.Fatalf("expected stream dicts isolated from legacy dict_entries, got %+v err=%v", legacy, err)
	}

	// First-row denial when requested units exceed budget must not create a row and must return zero UpdatedAt.
	firstDay := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	okFirst, qFirst, err := st.ConsumeYouTubeQuota(ctx, firstDay, 1500, 1000)
	if err != nil || okFirst || qFirst.UnitsUsed != 0 || !qFirst.UpdatedAt.IsZero() {
		t.Fatalf("expected first-row over-budget denial with zero UpdatedAt: ok=%v q=%+v err=%v", okFirst, qFirst, err)
	}

	// YouTube daily quota aligned to America/Los_Angeles (PT).
	// 2026-07-01T06:59:00Z is 2026-06-30 23:59 PDT; 2 minutes later is 2026-07-01 00:01 PDT.
	beforeMidnightPT := time.Date(2026, 7, 1, 6, 59, 0, 0, time.UTC)
	afterMidnightPT := time.Date(2026, 7, 1, 7, 1, 0, 0, time.UTC)
	ok1, q1, err := st.ConsumeYouTubeQuota(ctx, beforeMidnightPT, 600, 1000)
	if err != nil || !ok1 || q1.UnitsUsed != 600 || q1.DayPT != "2026-06-30" {
		t.Fatalf("ConsumeYouTubeQuota 1: ok=%v q=%+v err=%v", ok1, q1, err)
	}
	ok2, q2, err := st.ConsumeYouTubeQuota(ctx, beforeMidnightPT, 500, 1000)
	if err != nil || ok2 || q2.UnitsUsed != 600 {
		t.Fatalf("expected budget denial without mutation: ok=%v q=%+v err=%v", ok2, q2, err)
	}
	ok3, q3, err := st.ConsumeYouTubeQuota(ctx, afterMidnightPT, 500, 1000)
	if err != nil || !ok3 || q3.UnitsUsed != 500 || q3.DayPT != "2026-07-01" {
		t.Fatalf("expected fresh PT day reset: ok=%v q=%+v err=%v", ok3, q3, err)
	}

	// Cascade delete non-Discord workspace cleans up dependents.
	deleted, err := st.DeleteWorkspace(ctx, "ws_01test")
	if err != nil || !deleted {
		t.Fatalf("DeleteWorkspace: deleted=%v err=%v", deleted, err)
	}
	if byHash2, err := st.GetStreamSessionByTokenHash(ctx, "deadbeef0123456789"); err != nil || byHash2 != nil {
		t.Fatalf("expected stream session removed on workspace delete, got %+v err=%v", byHash2, err)
	}
}
