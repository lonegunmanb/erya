package server

import "net/http"

// handleListOverlayItems reserves the production route for the Slice 105 tests.
func (h *overlayHandlers) handleListOverlayItems(w http.ResponseWriter, _ *http.Request) {
	WriteError(w, http.StatusNotImplemented, "NOT_IMPLEMENTED", "overlay item listing is pending")
}
