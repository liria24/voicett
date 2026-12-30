package discordx

import (
	"testing"

	"github.com/disgoorg/disgo/events"
)

func TestComponentRouterDispatch(t *testing.T) {
	t.Parallel()
	var eventsSeen []string
	router := NewComponentRouter()
	router.HandleComponent("btn:action", func(*events.ComponentInteractionCreate) {
		eventsSeen = append(eventsSeen, "action")
	})
	router.HandleComponentPrefix("btn:add:", func(*events.ComponentInteractionCreate) {
		eventsSeen = append(eventsSeen, "add")
	})
	router.HandleModal("modal:exact", func(*events.ModalSubmitInteractionCreate) {
		eventsSeen = append(eventsSeen, "modal-exact")
	})
	router.HandleModalPrefix("modal:pref:", func(*events.ModalSubmitInteractionCreate) {
		eventsSeen = append(eventsSeen, "modal-pref")
	})

	if !router.DispatchComponent("btn:action", nil) {
		t.Fatal("expected btn:action handled")
	}
	if !router.DispatchComponent("btn:add:2", nil) {
		t.Fatal("expected btn:add:2 handled")
	}
	if router.DispatchComponent("btn:unknown", nil) {
		t.Fatal("expected btn:unknown unhandled")
	}
	if !router.DispatchModal("modal:exact", nil) {
		t.Fatal("expected modal:exact handled")
	}
	if !router.DispatchModal("modal:pref:9", nil) {
		t.Fatal("expected modal:pref:9 handled")
	}
	if router.DispatchModal("modal:unknown", nil) {
		t.Fatal("expected modal:unknown unhandled")
	}

	want := []string{"action", "add", "modal-exact", "modal-pref"}
	if len(eventsSeen) != len(want) {
		t.Fatalf("eventsSeen = %v, want %v", eventsSeen, want)
	}
	for i := range want {
		if eventsSeen[i] != want[i] {
			t.Fatalf("eventsSeen[%d] = %q, want %q", i, eventsSeen[i], want[i])
		}
	}
}
