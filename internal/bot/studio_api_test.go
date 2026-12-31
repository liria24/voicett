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

func newTestStudioBot(t *testing.T) *Bot {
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

func TestStudioAPIOwnershipIDORRotationBindingsAndDict(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := newTestStudioBot(t)

	ownerA := oidc.StudioActorClaims{Subject: "usr_alice", Scope: "studio:read studio:write studio:token:rotate"}
	ownerB := oidc.StudioActorClaims{Subject: "usr_bob", Scope: "studio:read studio:write studio:token:rotate"}

	// 1. Alice creates a workspace.
	ws, err := b.StudioCreateWorkspace(ctx, ownerA, StudioWorkspaceCreateRequest{})
	if err != nil {
		t.Fatalf("StudioCreateWorkspace: %v", err)
	}
	if !strings.HasPrefix(ws.WorkspaceID, "ws_") || ws.DefaultProvider != "voicevox" || ws.SpeedScale != 1.15 {
		t.Fatalf("unexpected workspace defaults: %+v", ws)
	}

	// 2. Bob MUST get 403 ErrStudioForbidden on every workspace-scoped call (IDOR prevention).
	if _, err := b.StudioGetWorkspace(ctx, ownerB, ws.WorkspaceID); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("Bob get workspace expected ErrStudioForbidden, got %v", err)
	}
	maxChars := 40
	if _, err := b.StudioUpdateWorkspace(ctx, ownerB, ws.WorkspaceID, StudioWorkspaceUpdateRequest{MaxChars: &maxChars}); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("Bob update workspace expected ErrStudioForbidden, got %v", err)
	}
	if _, err := b.StudioDeleteWorkspace(ctx, ownerB, ws.WorkspaceID); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("Bob delete workspace expected ErrStudioForbidden, got %v", err)
	}
	// Discord legacy workspace IDs must also be blocked from Studio API.
	if _, err := b.StudioGetWorkspace(ctx, ownerA, "discord:1234567890"); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("discord:* workspace access expected ErrStudioForbidden, got %v", err)
	}

	// 3. Alice creates an OBS session -> plaintext token returned ONCE; list hides token; rotate replaces hash.
	sess, err := b.StudioCreateSession(ctx, ownerA, ws.WorkspaceID, StudioSessionCreateRequest{})
	if err != nil {
		t.Fatalf("StudioCreateSession: %v", err)
	}
	if len(sess.OBSToken) != 64 {
		t.Fatalf("expected 64-char hex OBS token, got len=%d", len(sess.OBSToken))
	}
	origHash := obs.HashOBSToken(sess.OBSToken)
	row, err := b.store.GetStreamSessionByTokenHash(ctx, origHash)
	if err != nil || row == nil || row.SessionID != sess.SessionID {
		t.Fatalf("expected session resolvable by original token hash: row=%+v err=%v", row, err)
	}

	listRes, err := b.StudioListSessions(ctx, ownerA, ws.WorkspaceID)
	if err != nil {
		t.Fatalf("StudioListSessions: %v", err)
	}
	listed := listRes["sessions"].([]StudioSessionDTO)
	if len(listed) != 1 || listed[0].OBSToken != "" {
		t.Fatalf("list sessions must never expose plaintext OBS token: %+v", listed)
	}

	rotated, err := b.StudioRotateSessionToken(ctx, ownerA, ws.WorkspaceID, sess.SessionID)
	if err != nil {
		t.Fatalf("StudioRotateSessionToken: %v", err)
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
	if _, err := b.StudioUpsertBinding(ctx, ownerA, ws.WorkspaceID, StudioBindingUpsertRequest{
		Platform:   "twitch",
		ExternalID: "1001",
		Role:       "source",
		ConfigJSON: `{"refresh_token":"secret"}`,
	}); !errors.Is(err, ErrStudioBadRequest) {
		t.Fatalf("expected ErrStudioBadRequest for oauth secret in binding config, got %v", err)
	}

	if _, err := b.StudioUpsertBinding(ctx, ownerA, ws.WorkspaceID, StudioBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "@invalidhandle",
		Role:       "source",
	}); !errors.Is(err, ErrStudioBadRequest) {
		t.Fatalf("expected ErrStudioBadRequest for malformed youtube external_id, got %v", err)
	}
	if _, err := b.StudioUpsertBinding(ctx, ownerA, ws.WorkspaceID, StudioBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "UC1234567890123456789012",
		Role:       "source",
		ConfigJSON: `{"api_key":123}`,
	}); !errors.Is(err, ErrStudioBadRequest) {
		t.Fatalf("expected ErrStudioBadRequest for non-string api_key, got %v", err)
	}

	ytBind, err := b.StudioUpsertBinding(ctx, ownerA, ws.WorkspaceID, StudioBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "UC1234567890123456789012",
		Role:       "source",
		ConfigJSON: `{"api_key":"AIzaTestKey","poll_floor_ms":5000}`,
	})
	if err != nil {
		t.Fatalf("StudioUpsertBinding youtube: %v", err)
	}
	if !ytBind.HasAPIKey || strings.Contains(ytBind.ConfigJSON, "AIzaTestKey") {
		t.Fatalf("binding DTO leaked api_key or missed has_api_key: %+v", ytBind)
	}

	// 4b. Bob MUST NOT hijack Alice's active Twitch source binding (#1).
	if _, err := b.StudioUpsertBinding(ctx, ownerA, ws.WorkspaceID, StudioBindingUpsertRequest{
		Platform:   "twitch",
		ExternalID: "1001",
		Role:       "source",
	}); err != nil {
		t.Fatalf("Alice twitch binding: %v", err)
	}
	wsBob, err := b.StudioCreateWorkspace(ctx, ownerB, StudioWorkspaceCreateRequest{})
	if err != nil {
		t.Fatalf("Bob create workspace: %v", err)
	}
	if _, err := b.StudioUpsertBinding(ctx, ownerB, wsBob.WorkspaceID, StudioBindingUpsertRequest{
		Platform:   "twitch",
		ExternalID: "1001",
		Role:       "source",
	}); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("Bob binding Alice's twitch broadcaster expected ErrStudioForbidden, got %v", err)
	}

	// 4c. StudioUpdateSession MUST preserve rotated OBS token hash (#2).
	capOn := true
	updatedSess, err := b.StudioUpdateSession(ctx, ownerA, ws.WorkspaceID, sess.SessionID, StudioSessionUpdateRequest{
		CaptionEnabled: &capOn,
	})
	if err != nil || !updatedSess.CaptionEnabled {
		t.Fatalf("StudioUpdateSession: %+v err=%v", updatedSess, err)
	}
	if newRow, _ := b.store.GetStreamSessionByTokenHash(ctx, obs.HashOBSToken(rotated.OBSToken)); newRow == nil {
		t.Fatal("StudioUpdateSession clobbered rotated OBS token hash")
	}

	// 5. Workspace dictionary CRUD validates regex, rejects empty-matching regex, and preserves explicit priority 0 (#8).
	if _, err := b.StudioUpsertDict(ctx, ownerA, ws.WorkspaceID, StudioDictUpsertRequest{
		Pattern:     ".*",
		IsRegex:     true,
		Replacement: "bad",
	}); !errors.Is(err, ErrStudioBadRequest) {
		t.Fatalf("zero-width regex expected ErrStudioBadRequest, got %v", err)
	}
	zeroPrio := 0
	dictEntry, err := b.StudioUpsertDict(ctx, ownerA, ws.WorkspaceID, StudioDictUpsertRequest{
		Pattern:     "gg",
		Replacement: "じーじー",
		Priority:    &zeroPrio,
	})
	if err != nil || dictEntry.EntryID <= 0 || dictEntry.Priority != 0 {
		t.Fatalf("StudioUpsertDict expected priority 0 preserved: %+v err=%v", dictEntry, err)
	}

	// 6. Status endpoint returns privacy-safe session/source snapshot.
	status, err := b.StudioWorkspaceStatus(ctx, ownerA, ws.WorkspaceID)
	if err != nil || status.WorkspaceID != ws.WorkspaceID || len(status.Sessions) != 1 {
		t.Fatalf("StudioWorkspaceStatus: %+v err=%v", status, err)
	}

	// 7. Delete workspace cleans up sessions and bindings.
	if _, err := b.StudioDeleteWorkspace(ctx, ownerA, ws.WorkspaceID); err != nil {
		t.Fatalf("StudioDeleteWorkspace: %v", err)
	}
	if _, err := b.StudioGetWorkspace(ctx, ownerA, ws.WorkspaceID); !errors.Is(err, ErrStudioNotFound) {
		t.Fatalf("deleted workspace expected ErrStudioNotFound, got %v", err)
	}
}

func TestStudioAPIListDeleteAndConfigMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := newTestStudioBot(t)

	ownerA := oidc.StudioActorClaims{Subject: "usr_list_a", Scope: "studio:read studio:write studio:token:rotate"}
	ownerB := oidc.StudioActorClaims{Subject: "usr_list_b", Scope: "studio:read studio:write studio:token:rotate"}

	wsA, err := b.StudioCreateWorkspace(ctx, ownerA, StudioWorkspaceCreateRequest{})
	if err != nil {
		t.Fatalf("create wsA: %v", err)
	}
	if _, err := b.StudioCreateWorkspace(ctx, ownerB, StudioWorkspaceCreateRequest{}); err != nil {
		t.Fatalf("create wsB: %v", err)
	}

	// 1. StudioListWorkspaces isolates workspaces by actor subject.
	listA, err := b.StudioListWorkspaces(ctx, ownerA)
	if err != nil {
		t.Fatalf("StudioListWorkspaces(A): %v", err)
	}
	wsListA, ok := listA["workspaces"].([]StudioWorkspaceDTO)
	if !ok || len(wsListA) != 1 || wsListA[0].WorkspaceID != wsA.WorkspaceID {
		t.Fatalf("expected only wsA for ownerA, got ok=%v list=%+v", ok, listA["workspaces"])
	}

	// 2. StudioUpdateWorkspace persists valid updates and rejects out-of-range values.
	badSpeed := 9.9
	if _, err := b.StudioUpdateWorkspace(ctx, ownerA, wsA.WorkspaceID, StudioWorkspaceUpdateRequest{SpeedScale: &badSpeed}); !errors.Is(err, ErrStudioBadRequest) {
		t.Fatalf("bad workspace speed expected ErrStudioBadRequest, got %v", err)
	}
	goodSpeed := 1.2
	maxChars := 80
	updWS, err := b.StudioUpdateWorkspace(ctx, ownerA, wsA.WorkspaceID, StudioWorkspaceUpdateRequest{
		SpeedScale: &goodSpeed,
		MaxChars:   &maxChars,
	})
	if err != nil || updWS.SpeedScale != 1.2 || updWS.MaxChars != 80 {
		t.Fatalf("StudioUpdateWorkspace: %+v err=%v", updWS, err)
	}

	// 3. Binding upsert preserves existing BYO api_key when omitted on update; list/delete enforce ownership.
	bind1, err := b.StudioUpsertBinding(ctx, ownerA, wsA.WorkspaceID, StudioBindingUpsertRequest{
		Platform:   "youtube",
		ExternalID: "UCaaaaaaaaaaaaaaaaaaaaaa",
		Role:       "source",
		ConfigJSON: `{"api_key":"AIzaSecretKeepMe","poll_floor_ms":4000}`,
	})
	if err != nil || !bind1.HasAPIKey {
		t.Fatalf("first youtube binding: %+v err=%v", bind1, err)
	}
	bind2, err := b.StudioUpsertBinding(ctx, ownerA, wsA.WorkspaceID, StudioBindingUpsertRequest{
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

	bindsRes, err := b.StudioListBindings(ctx, ownerA, wsA.WorkspaceID)
	if err != nil {
		t.Fatalf("StudioListBindings: %v", err)
	}
	if items, ok := bindsRes["bindings"].([]StudioBindingDTO); !ok || len(items) != 1 || !items[0].HasAPIKey {
		t.Fatalf("unexpected StudioListBindings result: ok=%v items=%+v", ok, bindsRes["bindings"])
	}
	if _, err := b.StudioDeleteBinding(ctx, ownerB, wsA.WorkspaceID, bind1.BindingID); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("Bob delete binding expected ErrStudioForbidden, got %v", err)
	}
	if _, err := b.StudioDeleteBinding(ctx, ownerA, wsA.WorkspaceID, bind1.BindingID); err != nil {
		t.Fatalf("Alice delete binding: %v", err)
	}
	if _, err := b.StudioDeleteBinding(ctx, ownerA, wsA.WorkspaceID, bind1.BindingID); !errors.Is(err, ErrStudioNotFound) {
		t.Fatalf("repeat delete binding expected ErrStudioNotFound, got %v", err)
	}

	// 4. Dictionary list and delete enforce ownership and clean up entries.
	dictEnt, err := b.StudioUpsertDict(ctx, ownerA, wsA.WorkspaceID, StudioDictUpsertRequest{
		Pattern:     "配信",
		Replacement: "はいしん",
	})
	if err != nil {
		t.Fatalf("StudioUpsertDict: %v", err)
	}
	dictList, err := b.StudioListDict(ctx, ownerA, wsA.WorkspaceID)
	if err != nil {
		t.Fatalf("StudioListDict: %v", err)
	}
	if entries, ok := dictList["entries"].([]StudioDictEntryDTO); !ok || len(entries) != 1 || entries[0].EntryID != dictEnt.EntryID {
		t.Fatalf("unexpected StudioListDict result: ok=%v entries=%+v", ok, dictList["entries"])
	}
	if _, err := b.StudioDeleteDict(ctx, ownerB, wsA.WorkspaceID, dictEnt.EntryID); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("Bob delete dict expected ErrStudioForbidden, got %v", err)
	}
	if _, err := b.StudioDeleteDict(ctx, ownerA, wsA.WorkspaceID, dictEnt.EntryID); err != nil {
		t.Fatalf("Alice delete dict: %v", err)
	}
	if _, err := b.StudioDeleteDict(ctx, ownerA, wsA.WorkspaceID, dictEnt.EntryID); !errors.Is(err, ErrStudioNotFound) {
		t.Fatalf("repeat delete dict expected ErrStudioNotFound, got %v", err)
	}

	// 5. Session delete removes session from SQLite, revokes token hash, and blocks IDOR.
	sess, err := b.StudioCreateSession(ctx, ownerA, wsA.WorkspaceID, StudioSessionCreateRequest{})
	if err != nil {
		t.Fatalf("StudioCreateSession: %v", err)
	}
	tokHash := obs.HashOBSToken(sess.OBSToken)
	if _, err := b.StudioDeleteSession(ctx, ownerB, wsA.WorkspaceID, sess.SessionID); !errors.Is(err, ErrStudioForbidden) {
		t.Fatalf("Bob delete session expected ErrStudioForbidden, got %v", err)
	}
	if _, err := b.StudioDeleteSession(ctx, ownerA, wsA.WorkspaceID, sess.SessionID); err != nil {
		t.Fatalf("Alice delete session: %v", err)
	}
	row, err := b.store.GetStreamSessionByTokenHash(ctx, tokHash)
	if err != nil {
		t.Fatalf("GetStreamSessionByTokenHash: %v", err)
	}
	if row != nil {
		t.Fatalf("deleted session token hash must no longer resolve, got %+v", row)
	}
	if _, err := b.StudioDeleteSession(ctx, ownerA, wsA.WorkspaceID, sess.SessionID); !errors.Is(err, ErrStudioNotFound) {
		t.Fatalf("repeat delete session expected ErrStudioNotFound, got %v", err)
	}
}
