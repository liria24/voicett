package session

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

// RoleVoiceOverride configures an optional voice override for a specific viewer role tier.
type RoleVoiceOverride struct {
	Provider   string   `json:"provider,omitempty"`
	VoiceID    string   `json:"voice_id,omitempty"`
	StyleID    *int     `json:"style_id,omitempty"`
	SpeedScale *float64 `json:"speed_scale,omitempty"`
	PitchScale *float64 `json:"pitch_scale,omitempty"`
}

// RoleVoicesConfig holds optional role-tiered voice overrides stored in stream_sessions.role_voices_json.
type RoleVoicesConfig struct {
	Broadcaster *RoleVoiceOverride `json:"broadcaster,omitempty"`
	Moderator   *RoleVoiceOverride `json:"moderator,omitempty"`
	VIP         *RoleVoiceOverride `json:"vip,omitempty"`
	Subscriber  *RoleVoiceOverride `json:"subscriber,omitempty"`
	Superchat   *RoleVoiceOverride `json:"superchat,omitempty"`
}

// WorkspaceSpeakerResolver resolves TTS voice parameters for a livestream session using
// workspace defaults (default engine: voicevox) and optional role-tiered overrides.
type WorkspaceSpeakerResolver struct {
	store     store.WorkspaceStore
	sessionID string
	catalog   *speech.SpeakerCatalog
}

// NewWorkspaceSpeakerResolver builds a SpeakerResolver backed by store.WorkspaceStore.
func NewWorkspaceSpeakerResolver(st store.WorkspaceStore, sessionID string, catalog *speech.SpeakerCatalog) *WorkspaceSpeakerResolver {
	return &WorkspaceSpeakerResolver{
		store:     st,
		sessionID: strings.TrimSpace(sessionID),
		catalog:   catalog,
	}
}

// Resolve selects the SynthesisRequest, required credit label, and configured volume percentage.
// When needsServerVolumeRescale is false (OBS Browser Source), req.VolumePercent is forced to 100
// so Router always hits the canonical vol100 Opus cache at 0 server rescale CPU.
func (r *WorkspaceSpeakerResolver) Resolve(
	ctx context.Context,
	msg InboundMessage,
	needsServerVolumeRescale bool,
) (speech.SynthesisRequest, string, int, error) {
	req := speech.SynthesisRequest{
		Provider:      speech.ProviderVoicevox,
		VoiceID:       speech.DefaultOpenJTalkVoiceID,
		StyleID:       speech.DefaultStyleID,
		SpeedScale:    1.15,
		VolumePercent: 100,
	}
	configuredVolume := 100

	if r != nil && r.store != nil && msg.WorkspaceID != "" {
		ws, _, err := r.store.GetWorkspace(ctx, msg.WorkspaceID)
		if err != nil {
			return speech.SynthesisRequest{}, "", 100, fmt.Errorf("resolve workspace %s: %w", msg.WorkspaceID, err)
		}
		req.Provider = cmp.Or(ws.DefaultProvider, speech.ProviderVoicevox)
		req.VoiceID = cmp.Or(ws.DefaultVoiceID, speech.DefaultOpenJTalkVoiceID)
		req.StyleID = ws.DefaultStyleID
		if ws.SpeedScale > 0 {
			req.SpeedScale = ws.SpeedScale
		}
		if ws.VolumePercent > 0 {
			configuredVolume = ws.VolumePercent
		}

		if r.sessionID != "" {
			ss, err := r.store.GetStreamSession(ctx, r.sessionID)
			if err == nil && ss != nil && ss.SpeakerMode == store.SpeakerModeRoleTiered && ss.RoleVoicesJSON != "" {
				var tiers RoleVoicesConfig
				if json.Unmarshal([]byte(ss.RoleVoicesJSON), &tiers) == nil {
					if ov := selectRoleOverride(msg, tiers); ov != nil {
						applyRoleOverride(&req, ov)
					}
				}
			}
		}
	}

	if needsServerVolumeRescale {
		req.VolumePercent = configuredVolume
	} else {
		req.VolumePercent = 100
	}
	req = speech.NormalizeRequest(req)
	credit := CreditLabelForRequest(req, r.catalog)
	return req, credit, speech.NormalizeVolumePercent(configuredVolume), nil
}

// VVMKeyForRequest builds a stable residency key identifying the voice/VVM bucket for SessionCoordinator.
func VVMKeyForRequest(req speech.SynthesisRequest) string {
	norm := speech.NormalizeRequest(req)
	switch norm.Provider {
	case speech.ProviderVoicevox:
		return fmt.Sprintf("voicevox:style:%d", norm.StyleID)
	case speech.ProviderChibi:
		return "chibi:" + norm.VoiceID
	default:
		return "openjtalk:" + norm.VoiceID
	}
}

// CreditLabelForRequest produces the required attribution label for overlays and /studio.
func CreditLabelForRequest(req speech.SynthesisRequest, catalog *speech.SpeakerCatalog) string {
	norm := speech.NormalizeRequest(req)
	switch norm.Provider {
	case speech.ProviderVoicevox:
		if catalog != nil {
			if st, ok := catalog.Lookup(norm.StyleID); ok && st.SpeakerName != "" {
				return "VOICEVOX:" + st.SpeakerName
			}
		}
		return "VOICEVOX"
	case speech.ProviderChibi:
		return "Chibi-TTS"
	default:
		return "Open JTalk"
	}
}

func selectRoleOverride(msg InboundMessage, tiers RoleVoicesConfig) *RoleVoiceOverride {
	if msg.Priority >= 1 && tiers.Superchat != nil {
		return tiers.Superchat
	}
	if msg.Actor.RoleFlags&RoleBroadcaster != 0 && tiers.Broadcaster != nil {
		return tiers.Broadcaster
	}
	if msg.Actor.RoleFlags&RoleModerator != 0 && tiers.Moderator != nil {
		return tiers.Moderator
	}
	if msg.Actor.RoleFlags&RoleVIP != 0 && tiers.VIP != nil {
		return tiers.VIP
	}
	if msg.Actor.RoleFlags&RoleSubscriber != 0 && tiers.Subscriber != nil {
		return tiers.Subscriber
	}
	return nil
}

func applyRoleOverride(req *speech.SynthesisRequest, ov *RoleVoiceOverride) {
	if ov == nil {
		return
	}
	if ov.Provider != "" {
		req.Provider = ov.Provider
	}
	if ov.VoiceID != "" {
		req.VoiceID = ov.VoiceID
	}
	if ov.StyleID != nil {
		req.StyleID = *ov.StyleID
	}
	if ov.SpeedScale != nil && *ov.SpeedScale > 0 {
		req.SpeedScale = *ov.SpeedScale
	}
	if ov.PitchScale != nil {
		req.PitchScale = *ov.PitchScale
	}
}
