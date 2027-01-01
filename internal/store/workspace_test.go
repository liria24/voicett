package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStreamWorkspaceBindingsSessionsDictAndYouTubePTQuota(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	ctx := context.Background()

	defWS, found, err := st.GetWorkspace(ctx, "ws_new")
	if err != nil || found {
		t.Fatalf("expected missing default workspace, found=%v err=%v", found, err)
	}
	if defWS.DefaultProvider != "voicevox" || defWS.SpeedScale != 1.15 || defWS.MaxChars != 60 {
		t.Fatalf("unexpected default stream workspace: %+v", defWS)
	}

	ws := Workspace{
		WorkspaceID:     "ws_01test",
		Name:            "  配信メイン  ",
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
	if err != nil || len(owned) != 1 || owned[0].WorkspaceID != "ws_01test" || owned[0].Name != "配信メイン" {
		t.Fatalf("ListWorkspacesByOwner: %+v err=%v", owned, err)
	}
	gotWS, foundWS, err := st.GetWorkspace(ctx, "ws_01test")
	if err != nil || !foundWS || gotWS.Name != "配信メイン" {
		t.Fatalf("GetWorkspace: %+v found=%v err=%v", gotWS, foundWS, err)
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
	if legacy, err := st.ListDictEntries(ctx, "ws_01test"); err != nil || len(legacy) != 0 {
		t.Fatalf("expected stream dicts isolated from legacy dict_entries, got %+v err=%v", legacy, err)
	}

	firstDay := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	okFirst, qFirst, err := st.ConsumeYouTubeQuota(ctx, firstDay, 1500, 1000)
	if err != nil || okFirst || qFirst.UnitsUsed != 0 || !qFirst.UpdatedAt.IsZero() {
		t.Fatalf("expected first-row over-budget denial with zero UpdatedAt: ok=%v q=%+v err=%v", okFirst, qFirst, err)
	}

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

	deleted, err := st.DeleteWorkspace(ctx, "ws_01test")
	if err != nil || !deleted {
		t.Fatalf("DeleteWorkspace: deleted=%v err=%v", deleted, err)
	}
	if byHash2, err := st.GetStreamSessionByTokenHash(ctx, "deadbeef0123456789"); err != nil || byHash2 != nil {
		t.Fatalf("expected stream session removed on workspace delete, got %+v err=%v", byHash2, err)
	}
}

func TestWorkspaceAtomicOperationsOwnershipQuotaAndConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Now().UTC()
	if err := st.CreateWorkspaceAtomic(ctx, Workspace{WorkspaceID: "ws_a1", Kind: "stream_channel", OwnerAccountID: "owner-a", UpdatedAt: now}, 1); err != nil {
		t.Fatalf("CreateWorkspaceAtomic A1: %v", err)
	}
	if err := st.CreateWorkspaceAtomic(ctx, Workspace{WorkspaceID: "ws_a2", Kind: "stream_channel", OwnerAccountID: "owner-a", UpdatedAt: now}, 1); !errors.Is(err, ErrWorkspaceQuotaExceeded) {
		t.Fatalf("expected ErrWorkspaceQuotaExceeded for second workspace, got %v", err)
	}
	if err := st.CreateWorkspaceAtomic(ctx, Workspace{WorkspaceID: "ws_b1", Kind: "stream_channel", OwnerAccountID: "owner-b", UpdatedAt: now}, 2); err != nil {
		t.Fatalf("CreateWorkspaceAtomic B1: %v", err)
	}

	if err := st.UpdateWorkspaceAtomic(ctx, "owner-b", Workspace{WorkspaceID: "ws_a1", DefaultProvider: "chibi", UpdatedAt: now}); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden on cross-owner update, got %v", err)
	}
	if err := st.UpdateWorkspaceAtomic(ctx, "owner-a", Workspace{WorkspaceID: "ws_missing", DefaultProvider: "chibi", UpdatedAt: now}); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("expected ErrWorkspaceNotFound on missing workspace update, got %v", err)
	}

	if err := st.CreateStreamSessionAtomic(ctx, "owner-a", StreamSession{SessionID: "s1", WorkspaceID: "ws_a1", OBSTokenHash: "h1", UpdatedAt: now}, 1); err != nil {
		t.Fatalf("CreateStreamSessionAtomic s1: %v", err)
	}
	if err := st.CreateStreamSessionAtomic(ctx, "owner-a", StreamSession{SessionID: "s2", WorkspaceID: "ws_a1", OBSTokenHash: "h2", UpdatedAt: now}, 1); !errors.Is(err, ErrWorkspaceQuotaExceeded) {
		t.Fatalf("expected ErrWorkspaceQuotaExceeded for second session, got %v", err)
	}
	if err := st.CreateStreamSessionAtomic(ctx, "owner-b", StreamSession{SessionID: "s3", WorkspaceID: "ws_a1", OBSTokenHash: "h3", UpdatedAt: now}, 5); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for cross-owner session, got %v", err)
	}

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

	// Empty ownerAccountID must fail closed with ErrWorkspaceForbidden on every *Atomic method.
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

func TestWorkspaceSessionsBindingsDictAndActorPrefCRUD(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	if err := st.UpsertWorkspace(ctx, Workspace{
		WorkspaceID: "ws_crud", Kind: WorkspaceKindStreamChannel, OwnerAccountID: "owner-crud", UpdatedAt: base,
	}); err != nil {
		t.Fatalf("UpsertWorkspace: %v", err)
	}

	// 1. StreamSession Get, List, UpdateStatus, UpdateSettings, UpdateTokenHash, Delete.
	if got, err := st.GetStreamSession(ctx, "missing"); err != nil || got != nil {
		t.Fatalf("expected missing session nil, got %+v err=%v", got, err)
	}
	for _, id := range []string{"sess_1", "sess_2"} {
		if err := st.UpsertStreamSession(ctx, StreamSession{
			SessionID: id, WorkspaceID: "ws_crud", OBSTokenHash: "hash_" + id, Status: StreamStatusIdle, UpdatedAt: base,
		}); err != nil {
			t.Fatalf("UpsertStreamSession %s: %v", id, err)
		}
	}
	if err := st.UpdateStreamSessionStatus(ctx, "sess_1", StreamStatusActive, base.Add(time.Minute)); err != nil {
		t.Fatalf("UpdateStreamSessionStatus: %v", err)
	}
	if ok, err := st.UpdateStreamSessionSettings(ctx, "ws_crud", "sess_1", SpeakerModeRoleTiered, `{"mod":"yamato"}`, true, false, base.Add(2*time.Minute)); err != nil || !ok {
		t.Fatalf("UpdateStreamSessionSettings: ok=%v err=%v", ok, err)
	}
	if ok, err := st.UpdateStreamSessionTokenHash(ctx, "ws_crud", "sess_1", "rotated_hash_1", base.Add(3*time.Minute)); err != nil || !ok {
		t.Fatalf("UpdateStreamSessionTokenHash: ok=%v err=%v", ok, err)
	}
	gotS1, err := st.GetStreamSession(ctx, "sess_1")
	if err != nil || gotS1 == nil || gotS1.Status != StreamStatusActive || gotS1.OBSTokenHash != "rotated_hash_1" ||
		gotS1.SpeakerMode != SpeakerModeRoleTiered || !gotS1.CaptionEnabled || gotS1.CreditBadgeEnabled || gotS1.LastConnectedAt.IsZero() {
		t.Fatalf("unexpected sess_1 after targeted updates: %+v err=%v", gotS1, err)
	}
	listSess, err := st.ListStreamSessionsByWorkspace(ctx, "ws_crud")
	if err != nil || len(listSess) != 2 {
		t.Fatalf("ListStreamSessionsByWorkspace expected 2 sessions, got %+v err=%v", listSess, err)
	}
	if del, err := st.DeleteStreamSession(ctx, "ws_crud", "sess_2"); err != nil || !del {
		t.Fatalf("DeleteStreamSession sess_2: del=%v err=%v", del, err)
	}
	if del, err := st.DeleteStreamSession(ctx, "ws_crud", "sess_2"); err != nil || del {
		t.Fatalf("repeat DeleteStreamSession expected false, got del=%v err=%v", del, err)
	}

	// 2. Binding deletion.
	b, err := st.UpsertWorkspaceBinding(ctx, WorkspaceBinding{
		WorkspaceID: "ws_crud", Platform: "twitch", ExternalID: "tw_del", Role: "source", Enabled: true, UpdatedAt: base,
	})
	if err != nil {
		t.Fatalf("UpsertWorkspaceBinding: %v", err)
	}
	if del, err := st.DeleteWorkspaceBinding(ctx, "ws_crud", b.BindingID); err != nil || !del {
		t.Fatalf("DeleteWorkspaceBinding: del=%v err=%v", del, err)
	}
	if del, err := st.DeleteWorkspaceBinding(ctx, "ws_crud", b.BindingID); err != nil || del {
		t.Fatalf("repeat DeleteWorkspaceBinding expected false, got del=%v err=%v", del, err)
	}

	// 3. ActorVoicePref upsert/resolve for stream workspace (global fallback vs workspace override) + Discord dual-read/write.
	alpha := 0.55
	if err := st.UpsertActorVoicePref(ctx, ActorVoicePref{
		WorkspaceID: "", ActorPlatform: "twitch", ActorExternalID: "u_tw", Provider: "openjtalk", VoiceID: "mei_normal", SpeedScale: 1.1, AlphaScale: &alpha, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("UpsertActorVoicePref global: %v", err)
	}
	if p, err := st.ResolveActorVoicePref(ctx, "ws_crud", "twitch", "u_tw"); err != nil || p == nil || p.VoiceID != "mei_normal" || p.AlphaScale == nil || *p.AlphaScale != 0.55 {
		t.Fatalf("ResolveActorVoicePref global fallback: %+v err=%v", p, err)
	}
	if err := st.UpsertActorVoicePref(ctx, ActorVoicePref{
		WorkspaceID: "ws_crud", ActorPlatform: "twitch", ActorExternalID: "u_tw", Provider: "chibi", VoiceID: "yamato", SpeedScale: 1.2, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("UpsertActorVoicePref ws override: %v", err)
	}
	if p, err := st.ResolveActorVoicePref(ctx, "ws_crud", "twitch", "u_tw"); err != nil || p == nil || p.Provider != "chibi" || p.VoiceID != "yamato" {
		t.Fatalf("ResolveActorVoicePref workspace override: %+v err=%v", p, err)
	}
	// Discord Dual-Write/Dual-Read delegation.
	if err := st.UpsertActorVoicePref(ctx, ActorVoicePref{
		WorkspaceID: DiscordWorkspaceID("g_dual"), ActorPlatform: "discord", ActorExternalID: "u_dc", Provider: "voicevox", StyleID: 3, SpeedScale: 1.0, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("UpsertActorVoicePref discord dual: %v", err)
	}
	if p, err := st.ResolveActorVoicePref(ctx, DiscordWorkspaceID("g_dual"), "discord", "u_dc"); err != nil || p == nil || p.StyleID != 3 || p.WorkspaceID != DiscordWorkspaceID("g_dual") {
		t.Fatalf("ResolveActorVoicePref discord dual: %+v err=%v", p, err)
	}
	if legacyPref, err := st.GetUserPref(ctx, "g_dual", "u_dc"); err != nil || legacyPref == nil || legacyPref.Provider != "voicevox" || legacyPref.StyleID != 3 {
		t.Fatalf("underlying Discord user_prefs row missing after dual-write: %+v err=%v", legacyPref, err)
	}

	// 4. WorkspaceDictEntries list/delete for both stream workspace and Discord Dual-Read/Write.
	de, err := st.UpsertWorkspaceDictEntry(ctx, WorkspaceDictEntry{
		WorkspaceID: "ws_crud", Pattern: "草", Replacement: "くさ", Priority: 100, UpdatedAt: base,
	})
	if err != nil {
		t.Fatalf("UpsertWorkspaceDictEntry stream: %v", err)
	}
	if list, err := st.ListWorkspaceDictEntries(ctx, "ws_crud"); err != nil || len(list) != 1 || list[0].EntryID != de.EntryID {
		t.Fatalf("ListWorkspaceDictEntries stream: %+v err=%v", list, err)
	}
	if del, err := st.DeleteWorkspaceDictEntry(ctx, "ws_crud", de.EntryID); err != nil || !del {
		t.Fatalf("DeleteWorkspaceDictEntry stream: del=%v err=%v", del, err)
	}
	dcDe, err := st.UpsertWorkspaceDictEntry(ctx, WorkspaceDictEntry{
		WorkspaceID: DiscordWorkspaceID("g_dual"), Pattern: "GG", Replacement: "じーじー", Priority: 50, UpdatedAt: base,
	})
	if err != nil {
		t.Fatalf("UpsertWorkspaceDictEntry discord dual: %v", err)
	}
	if list, err := st.ListWorkspaceDictEntries(ctx, DiscordWorkspaceID("g_dual")); err != nil || len(list) != 1 || list[0].Pattern != "GG" {
		t.Fatalf("ListWorkspaceDictEntries discord dual: %+v err=%v", list, err)
	}
	if legacyDict, err := st.ListDictEntries(ctx, "g_dual"); err != nil || len(legacyDict) != 1 || legacyDict[0].Pattern != "GG" || legacyDict[0].Replacement != "じーじー" {
		t.Fatalf("underlying Discord dict_entries row missing after dual-write: %+v err=%v", legacyDict, err)
	}
	if del, err := st.DeleteWorkspaceDictEntry(ctx, DiscordWorkspaceID("g_dual"), dcDe.EntryID); err != nil || !del {
		t.Fatalf("DeleteWorkspaceDictEntry discord dual: del=%v err=%v", del, err)
	}
	if legacyDict, err := st.ListDictEntries(ctx, "g_dual"); err != nil || len(legacyDict) != 0 {
		t.Fatalf("underlying Discord dict_entries must be empty after dual-delete: %+v err=%v", legacyDict, err)
	}

	// 5. YouTubePTLocation & GetYouTubeQuotaDay.
	loc := YouTubePTLocation()
	if loc == nil || (loc.String() != "America/Los_Angeles" && loc.String() != "PST") {
		t.Fatalf("YouTubePTLocation = %v, want America/Los_Angeles or PST", loc)
	}
	qEmpty, err := st.GetYouTubeQuotaDay(ctx, "2026-12-30", 0)
	if err != nil || qEmpty.UnitsUsed != 0 || qEmpty.DailyBudget != DefaultYouTubeDailyQuotaBudget {
		t.Fatalf("GetYouTubeQuotaDay absent: %+v err=%v", qEmpty, err)
	}
	if ok, _, err := st.ConsumeYouTubeQuota(ctx, base, 250, 1000); err != nil || !ok {
		t.Fatalf("ConsumeYouTubeQuota: ok=%v err=%v", ok, err)
	}
	qDay := YouTubeQuotaDayPT(base)
	qLoaded, err := st.GetYouTubeQuotaDay(ctx, qDay, 1000)
	if err != nil || qLoaded.UnitsUsed != 250 || qLoaded.DailyBudget != 1000 {
		t.Fatalf("GetYouTubeQuotaDay loaded: %+v err=%v", qLoaded, err)
	}
}
