package discordx

import (
	"strings"

	"github.com/disgoorg/disgo/events"
)

// ComponentHandler handles a matched component interaction.
type ComponentHandler func(e *events.ComponentInteractionCreate)

// ModalHandler handles a matched modal submit interaction.
type ModalHandler func(e *events.ModalSubmitInteractionCreate)

type componentRoute struct {
	pattern string
	handler ComponentHandler
}

type modalRoute struct {
	pattern string
	handler ModalHandler
}

// ComponentRouter dispatches component and modal submit interactions by exact or prefix custom ID.
type ComponentRouter struct {
	exactComponents  map[string]ComponentHandler
	prefixComponents []componentRoute
	exactModals      map[string]ModalHandler
	prefixModals     []modalRoute
}

// NewComponentRouter creates an empty ComponentRouter.
func NewComponentRouter() *ComponentRouter {
	return &ComponentRouter{
		exactComponents: make(map[string]ComponentHandler),
		exactModals:     make(map[string]ModalHandler),
	}
}

// HandleComponent registers an exact custom ID component handler.
func (r *ComponentRouter) HandleComponent(customID string, handler ComponentHandler) {
	r.exactComponents[customID] = handler
}

// HandleComponentPrefix registers a prefix custom ID component handler.
func (r *ComponentRouter) HandleComponentPrefix(prefix string, handler ComponentHandler) {
	r.prefixComponents = append(r.prefixComponents, componentRoute{pattern: prefix, handler: handler})
}

// HandleModal registers an exact custom ID modal submit handler.
func (r *ComponentRouter) HandleModal(customID string, handler ModalHandler) {
	r.exactModals[customID] = handler
}

// HandleModalPrefix registers a prefix custom ID modal submit handler.
func (r *ComponentRouter) HandleModalPrefix(prefix string, handler ModalHandler) {
	r.prefixModals = append(r.prefixModals, modalRoute{pattern: prefix, handler: handler})
}

// DispatchComponent dispatches e to the matching component route, returning true if handled.
func (r *ComponentRouter) DispatchComponent(customID string, e *events.ComponentInteractionCreate) bool {
	if handler, ok := r.exactComponents[customID]; ok {
		handler(e)
		return true
	}
	for _, route := range r.prefixComponents {
		if strings.HasPrefix(customID, route.pattern) {
			route.handler(e)
			return true
		}
	}
	return false
}

// HasComponentRoute reports whether customID matches a registered exact or prefix component route.
func (r *ComponentRouter) HasComponentRoute(customID string) bool {
	if _, ok := r.exactComponents[customID]; ok {
		return true
	}
	for _, route := range r.prefixComponents {
		if strings.HasPrefix(customID, route.pattern) {
			return true
		}
	}
	return false
}

// HasModalRoute reports whether customID matches a registered exact or prefix modal route.
func (r *ComponentRouter) HasModalRoute(customID string) bool {
	if _, ok := r.exactModals[customID]; ok {
		return true
	}
	for _, route := range r.prefixModals {
		if strings.HasPrefix(customID, route.pattern) {
			return true
		}
	}
	return false
}

// DispatchModal dispatches e to the matching modal submit route, returning true if handled.
func (r *ComponentRouter) DispatchModal(customID string, e *events.ModalSubmitInteractionCreate) bool {
	if handler, ok := r.exactModals[customID]; ok {
		handler(e)
		return true
	}
	for _, route := range r.prefixModals {
		if strings.HasPrefix(customID, route.pattern) {
			route.handler(e)
			return true
		}
	}
	return false
}
