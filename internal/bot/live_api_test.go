package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/store"
)

func newTestLiveBot(t *testing.T) *Bot {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close(context.Background())
	})
	b := NewBot(Config{
		DataDir: t.TempDir(),
	}, st, authz.NewAuthorizer(nil), nil)
	t.Cleanup(func() {
		_ = b.Shutdown(context.Background())
	})
	return b
}

func TestLiveAPIOwnershipIDORRotationBindingsAndDict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := newTestLiveBot(t)

	ownerA := oidc.LiveActorClaims{Subject: "usr_alice", Scope: "live:read live:write live:token:rotate"}
	ownerB := oidc.LiveActorClaims{Subject: "usr_bob", Scope: "live:read live:write live:token:rotate"}

	// 1. Alice creates a workspace.
	ws, err := b.LiveCreateWorkspace(ctx, ownerA, LiveWorkspaceCreateRequest{})
	if err != nil {
		t.Fatalf("LiveCreateWorkspace: %v", err)
	}
	if !strings.HasPrefix(ws.WorkspaceID, "ws_") || ws.DefaultProvider != "voicevox" || ws.SpeedScale != 1.15 {
		t.Fatalf("unexpected workspace defaults: %+v", ws)
	}

	// 2. Bob MUST get 403 ErrLiveForbidden on every workspace-scoped call (IDOR prevention).
	if _, err := b.LiveGetWorkspace(ctx, ownerB, ws.WorkspaceID); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("Bob get workspace expected ErrLiveForbidden, got %v", err)
	}
	maxChars := 40
	if _, err := b.LiveUpdateWorkspace(ctx, ownerB, ws.WorkspaceID, LiveWorkspaceUpdateRequest{MaxChars: &maxChars}); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("Bob update workspace expected ErrLiveForbidden, got %v", err)
	}
	if _, err := b.LiveDeleteWorkspace(ctx, ownerB, ws.WorkspaceID); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("Bob delete workspace expected ErrLiveForbidden, got %v", err)
	}
	// Discord legacy workspace IDs must also be blocked from Live API.
	if _, err := b.LiveGetWorkspace(ctx, ownerA, "discord:1234567890"); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("discord:* workspace access expected ErrLiveForbidden, got %v", err)
	}

	// 3. Alice creates an OBS session -> plaintext token returned ONCE; list hides token; rotate replaces hash.
	sess, err := b.LiveCreateSession(ctx, ownerA, ws.WorkspaceID, LiveSessionCreateRequest{})
	if err != nil {
		t.Fatalf("LiveCreateSession: %v", err)
	}
	if len(sess.OBSToken) != 64 {
		t.Fatalf("expected 64-char hex OBS token, got len=%d", len(sess.OBSToken))
	}
	origHash := obs.HashOBSToken(sess.OBSToken)
	row, err := b.store.GetStreamSessionByTokenHash(ctx, origHash)
	if err != nil || row == nil || row.SessionID != sess.SessionID {
		t.Fatalf("expected session resolvable by original token hash: row=%+v err=%v", row, err)
	}

	listRes, err := b.LiveListSessions(ctx, ownerA, ws.WorkspaceID)
	if err != nil {
		t.Fatalf("LiveListSessions: %v", err)
	}
	listed := listRes["sessions"].([]LiveSessionDTO)
	if len(listed) != 1 || listed[0].OBSToken != "" {
		t.Fatalf("list sessions must never expose plaintext OBS token: %+v", listed)
	}

	rotated, err := b.LiveRotateSessionToken(ctx, ownerA, ws.WorkspaceID, sess.SessionID)
	if err != nil {
		t.Fatalf("LiveRotateSessionToken: %v", err)
	}
	if rotated.OBSToken == "" || rotated.OBSToken == sess.OBSToken {
		t.Fatalf("expected distinct rotated OBS token")
	}
	if oldRow, _ := b.store.GetStreamSessionByTokenHash(ctx, origHash); oldRow != nil {
		t.Fatal("old OBS token hash must no longer resolve after rotation")
	}
	if newRow, _ := b.store.GetStreamSessionByTokenHash(ctx, obs.HashOBSToken(rotated.OBSToken)); newRow == nil {
		t.Fatal("new OBS token hash must resolve after rotation")
	}

	// 4. Bindings reject OAuth secrets in SQLite (H5) and strip api_key from read responses while preserving it.
	if _, err := b.LiveUpsertBinding(ctx, ownerA, ws.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "twitch",
		ExternalID: "1001",
		Role:       "source",
		ConfigJSON: `{"refresh_token":"secret"}`,
	}); !errors.Is(err, ErrLiveBadRequest) {
		t.Fatalf("expected ErrLiveBadRequest for oauth secret in binding config, got %v", err)
	}

	if _, err := b.LiveUpsertBinding(ctx, ownerA, ws.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "@invalidhandle",
		Role:       "source",
	}); !errors.Is(err, ErrLiveBadRequest) {
		t.Fatalf("expected ErrLiveBadRequest for malformed youtube external_id, got %v", err)
	}
	if _, err := b.LiveUpsertBinding(ctx, ownerA, ws.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "UC1234567890123456789012",
		Role:       "source",
		ConfigJSON: `{"api_key":123}`,
	}); !errors.Is(err, ErrLiveBadRequest) {
		t.Fatalf("expected ErrLiveBadRequest for non-string api_key, got %v", err)
	}

	ytBind, err := b.LiveUpsertBinding(ctx, ownerA, ws.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "UC1234567890123456789012",
		Role:       "source",
		ConfigJSON: `{"api_key":"AIzaTestKey","poll_floor_ms":5000}`,
	})
	if err != nil {
		t.Fatalf("LiveUpsertBinding youtube: %v", err)
	}
	if !ytBind.HasAPIKey || strings.Contains(ytBind.ConfigJSON, "AIzaTestKey") {
		t.Fatalf("binding DTO leaked api_key or missed has_api_key: %+v", ytBind)
	}

	// 4b. Bob MUST NOT hijack Alice's active Twitch source binding (#1).
	if _, err := b.LiveUpsertBinding(ctx, ownerA, ws.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "twitch",
		ExternalID: "1001",
		Role:       "source",
	}); err != nil {
		t.Fatalf("Alice twitch binding: %v", err)
	}
	wsBob, err := b.LiveCreateWorkspace(ctx, ownerB, LiveWorkspaceCreateRequest{})
	if err != nil {
		t.Fatalf("Bob create workspace: %v", err)
	}
	if _, err := b.LiveUpsertBinding(ctx, ownerB, wsBob.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "twitch",
		ExternalID: "1001",
		Role:       "source",
	}); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("Bob binding Alice's twitch broadcaster expected ErrLiveForbidden, got %v", err)
	}

	// 4c. LiveUpdateSession MUST preserve rotated OBS token hash (#2).
	capOn := true
	updatedSess, err := b.LiveUpdateSession(ctx, ownerA, ws.WorkspaceID, sess.SessionID, LiveSessionUpdateRequest{
		CaptionEnabled: &capOn,
	})
	if err != nil || !updatedSess.CaptionEnabled {
		t.Fatalf("LiveUpdateSession: %+v err=%v", updatedSess, err)
	}
	if newRow, _ := b.store.GetStreamSessionByTokenHash(ctx, obs.HashOBSToken(rotated.OBSToken)); newRow == nil {
		t.Fatal("LiveUpdateSession clobbered rotated OBS token hash")
	}

	// 5. Workspace dictionary CRUD validates regex, rejects empty-matching regex, and preserves explicit priority 0 (#8).
	if _, err := b.LiveUpsertDict(ctx, ownerA, ws.WorkspaceID, LiveDictUpsertRequest{
		Pattern:     ".*",
		IsRegex:     true,
		Replacement: "bad",
	}); !errors.Is(err, ErrLiveBadRequest) {
		t.Fatalf("zero-width regex expected ErrLiveBadRequest, got %v", err)
	}
	zeroPrio := 0
	dictEntry, err := b.LiveUpsertDict(ctx, ownerA, ws.WorkspaceID, LiveDictUpsertRequest{
		Pattern:     "gg",
		Replacement: "じーじー",
		Priority:    &zeroPrio,
	})
	if err != nil || dictEntry.EntryID <= 0 || dictEntry.Priority != 0 {
		t.Fatalf("LiveUpsertDict expected priority 0 preserved: %+v err=%v", dictEntry, err)
	}

	// 6. Status endpoint returns privacy-safe session/source snapshot.
	status, err := b.LiveWorkspaceStatus(ctx, ownerA, ws.WorkspaceID)
	if err != nil || status.WorkspaceID != ws.WorkspaceID || len(status.Sessions) != 1 {
		t.Fatalf("LiveWorkspaceStatus: %+v err=%v", status, err)
	}

	// 7. Delete workspace cleans up sessions and bindings.
	if _, err := b.LiveDeleteWorkspace(ctx, ownerA, ws.WorkspaceID); err != nil {
		t.Fatalf("LiveDeleteWorkspace: %v", err)
	}
	if _, err := b.LiveGetWorkspace(ctx, ownerA, ws.WorkspaceID); !errors.Is(err, ErrLiveNotFound) {
		t.Fatalf("deleted workspace expected ErrLiveNotFound, got %v", err)
	}
}

func TestLiveAPIListDeleteAndConfigMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := newTestLiveBot(t)

	ownerA := oidc.LiveActorClaims{Subject: "usr_list_a", Scope: "live:read live:write live:token:rotate"}
	ownerB := oidc.LiveActorClaims{Subject: "usr_list_b", Scope: "live:read live:write live:token:rotate"}

	wsA, err := b.LiveCreateWorkspace(ctx, ownerA, LiveWorkspaceCreateRequest{})
	if err != nil {
		t.Fatalf("create wsA: %v", err)
	}
	if _, err := b.LiveCreateWorkspace(ctx, ownerB, LiveWorkspaceCreateRequest{}); err != nil {
		t.Fatalf("create wsB: %v", err)
	}

	// 1. LiveListWorkspaces isolates workspaces by actor subject.
	listA, err := b.LiveListWorkspaces(ctx, ownerA)
	if err != nil {
		t.Fatalf("LiveListWorkspaces(A): %v", err)
	}
	wsListA, ok := listA["workspaces"].([]LiveWorkspaceDTO)
	if !ok || len(wsListA) != 1 || wsListA[0].WorkspaceID != wsA.WorkspaceID {
		t.Fatalf("expected only wsA for ownerA, got ok=%v list=%+v", ok, listA["workspaces"])
	}

	// 2. LiveUpdateWorkspace persists valid updates and rejects out-of-range values.
	badSpeed := 9.9
	if _, err := b.LiveUpdateWorkspace(ctx, ownerA, wsA.WorkspaceID, LiveWorkspaceUpdateRequest{SpeedScale: &badSpeed}); !errors.Is(err, ErrLiveBadRequest) {
		t.Fatalf("bad workspace speed expected ErrLiveBadRequest, got %v", err)
	}
	goodSpeed := 1.2
	maxChars := 80
	updWS, err := b.LiveUpdateWorkspace(ctx, ownerA, wsA.WorkspaceID, LiveWorkspaceUpdateRequest{
		SpeedScale: &goodSpeed,
		MaxChars:   &maxChars,
	})
	if err != nil || updWS.SpeedScale != 1.2 || updWS.MaxChars != 80 {
		t.Fatalf("LiveUpdateWorkspace: %+v err=%v", updWS, err)
	}

	// 3. Binding upsert preserves existing BYO api_key when omitted on update; list/delete enforce ownership.
	bind1, err := b.LiveUpsertBinding(ctx, ownerA, wsA.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "UCaaaaaaaaaaaaaaaaaaaaaa",
		Role:       "source",
		ConfigJSON: `{"api_key":"AIzaSecretKeepMe","poll_floor_ms":4000}`,
	})
	if err != nil || !bind1.HasAPIKey {
		t.Fatalf("first youtube binding: %+v err=%v", bind1, err)
	}
	bind2, err := b.LiveUpsertBinding(ctx, ownerA, wsA.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "UCaaaaaaaaaaaaaaaaaaaaaa",
		Role:       "source",
		ConfigJSON: `{"poll_floor_ms":6000}`,
	})
	if err != nil || !bind2.HasAPIKey || strings.Contains(bind2.ConfigJSON, "AIzaSecretKeepMe") || !strings.Contains(bind2.ConfigJSON, `"poll_floor_ms":6000`) {
		t.Fatalf("updated binding must preserve api_key (sanitized in DTO) and apply poll_floor_ms=6000: %+v err=%v", bind2, err)
	}
	rawBinds, err := b.store.ListWorkspaceBindings(ctx, wsA.WorkspaceID)
	if err != nil || len(rawBinds) != 1 || !strings.Contains(rawBinds[0].ConfigJSON, "AIzaSecretKeepMe") || !strings.Contains(rawBinds[0].ConfigJSON, `"poll_floor_ms":6000`) {
		t.Fatalf("persisted binding row must keep BYO api_key and updated poll_floor_ms: rows=%+v err=%v", rawBinds, err)
	}

	bindsRes, err := b.LiveListBindings(ctx, ownerA, wsA.WorkspaceID)
	if err != nil {
		t.Fatalf("LiveListBindings: %v", err)
	}
	if items, ok := bindsRes["bindings"].([]LiveBindingDTO); !ok || len(items) != 1 || !items[0].HasAPIKey {
		t.Fatalf("unexpected LiveListBindings result: ok=%v items=%+v", ok, bindsRes["bindings"])
	}
	if _, err := b.LiveDeleteBinding(ctx, ownerB, wsA.WorkspaceID, bind1.BindingID); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("Bob delete binding expected ErrLiveForbidden, got %v", err)
	}
	if _, err := b.LiveDeleteBinding(ctx, ownerA, wsA.WorkspaceID, bind1.BindingID); err != nil {
		t.Fatalf("Alice delete binding: %v", err)
	}
	if _, err := b.LiveDeleteBinding(ctx, ownerA, wsA.WorkspaceID, bind1.BindingID); !errors.Is(err, ErrLiveNotFound) {
		t.Fatalf("repeat delete binding expected ErrLiveNotFound, got %v", err)
	}

	// 4. Dictionary list and delete enforce ownership and clean up entries.
	dictEnt, err := b.LiveUpsertDict(ctx, ownerA, wsA.WorkspaceID, LiveDictUpsertRequest{
		Pattern:     "配信",
		Replacement: "はいしん",
	})
	if err != nil {
		t.Fatalf("LiveUpsertDict: %v", err)
	}
	dictList, err := b.LiveListDict(ctx, ownerA, wsA.WorkspaceID)
	if err != nil {
		t.Fatalf("LiveListDict: %v", err)
	}
	if entries, ok := dictList["entries"].([]LiveDictEntryDTO); !ok || len(entries) != 1 || entries[0].EntryID != dictEnt.EntryID {
		t.Fatalf("unexpected LiveListDict result: ok=%v entries=%+v", ok, dictList["entries"])
	}
	if _, err := b.LiveDeleteDict(ctx, ownerB, wsA.WorkspaceID, dictEnt.EntryID); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("Bob delete dict expected ErrLiveForbidden, got %v", err)
	}
	if _, err := b.LiveDeleteDict(ctx, ownerA, wsA.WorkspaceID, dictEnt.EntryID); err != nil {
		t.Fatalf("Alice delete dict: %v", err)
	}
	if _, err := b.LiveDeleteDict(ctx, ownerA, wsA.WorkspaceID, dictEnt.EntryID); !errors.Is(err, ErrLiveNotFound) {
		t.Fatalf("repeat delete dict expected ErrLiveNotFound, got %v", err)
	}

	// 5. Session delete removes session from SQLite, revokes token hash, and blocks IDOR.
	sess, err := b.LiveCreateSession(ctx, ownerA, wsA.WorkspaceID, LiveSessionCreateRequest{})
	if err != nil {
		t.Fatalf("LiveCreateSession: %v", err)
	}
	tokHash := obs.HashOBSToken(sess.OBSToken)
	if _, err := b.LiveDeleteSession(ctx, ownerB, wsA.WorkspaceID, sess.SessionID); !errors.Is(err, ErrLiveForbidden) {
		t.Fatalf("Bob delete session expected ErrLiveForbidden, got %v", err)
	}
	if _, err := b.LiveDeleteSession(ctx, ownerA, wsA.WorkspaceID, sess.SessionID); err != nil {
		t.Fatalf("Alice delete session: %v", err)
	}
	row, err := b.store.GetStreamSessionByTokenHash(ctx, tokHash)
	if err != nil {
		t.Fatalf("GetStreamSessionByTokenHash: %v", err)
	}
	if row != nil {
		t.Fatalf("deleted session token hash must no longer resolve, got %+v", row)
	}
	if _, err := b.LiveDeleteSession(ctx, ownerA, wsA.WorkspaceID, sess.SessionID); !errors.Is(err, ErrLiveNotFound) {
		t.Fatalf("repeat delete session expected ErrLiveNotFound, got %v", err)
	}
}

func TestLiveAPIWorkspaceNameAndSessionCreditDefault(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := newTestLiveBot(t)
	owner := oidc.LiveActorClaims{Subject: "usr_name_test", Scope: "live:read live:write live:token:rotate"}

	// Reject names exceeding 64 runes or containing control characters.
	tooLong := strings.Repeat("あ", 65)
	if _, err := b.LiveCreateWorkspace(ctx, owner, LiveWorkspaceCreateRequest{Name: tooLong}); !errors.Is(err, ErrLiveBadRequest) {
		t.Fatalf("expected ErrLiveBadRequest for >64 rune name, got %v", err)
	}
	if _, err := b.LiveCreateWorkspace(ctx, owner, LiveWorkspaceCreateRequest{Name: "line1\nline2"}); !errors.Is(err, ErrLiveBadRequest) {
		t.Fatalf("expected ErrLiveBadRequest for control character in name, got %v", err)
	}

	// Trimmed valid 64-rune name succeeds and persists across rename.
	exact64 := strings.Repeat("あ", 64)
	ws, err := b.LiveCreateWorkspace(ctx, owner, LiveWorkspaceCreateRequest{Name: "  " + exact64 + "  "})
	if err != nil {
		t.Fatalf("LiveCreateWorkspace: %v", err)
	}
	if ws.Name != exact64 {
		t.Fatalf("expected trimmed 64-rune name, got %q", ws.Name)
	}

	renamed := "  YouTube 配信メイン  "
	updated, err := b.LiveUpdateWorkspace(ctx, owner, ws.WorkspaceID, LiveWorkspaceUpdateRequest{Name: &renamed})
	if err != nil {
		t.Fatalf("LiveUpdateWorkspace rename: %v", err)
	}
	if updated.Name != "YouTube 配信メイン" {
		t.Fatalf("expected renamed workspace, got %q", updated.Name)
	}

	// Omitting credit_badge_enabled defaults to false; explicit true is honored.
	sessDefault, err := b.LiveCreateSession(ctx, owner, ws.WorkspaceID, LiveSessionCreateRequest{})
	if err != nil {
		t.Fatalf("LiveCreateSession default: %v", err)
	}
	if sessDefault.CreditBadgeEnabled {
		t.Fatalf("expected default credit_badge_enabled=false, got true")
	}

	creditOn := true
	sessExplicit, err := b.LiveCreateSession(ctx, owner, ws.WorkspaceID, LiveSessionCreateRequest{CreditBadgeEnabled: &creditOn})
	if err != nil {
		t.Fatalf("LiveCreateSession explicit true: %v", err)
	}
	if !sessExplicit.CreditBadgeEnabled {
		t.Fatalf("expected explicit credit_badge_enabled=true, got false")
	}
}
