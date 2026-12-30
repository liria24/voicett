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
