package main

import (
	"encoding/json"
	"sync"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

type callbackEntry struct {
	handler         pluginapi.CallbackHandler
	oneShot         bool
	isModal         bool
	isEditorTab     bool
	replaceKey      string
	keepOpenButtons map[string]bool
}

// callbackRegistry manages host-dispatched plugin callbacks with bounded O(active) memory.
// Replacement-style registrations (modal dialogs, editor toolbars, gutter markers, tool windows,
// and custom editor tabs) automatically evict their superseded callback IDs.
type callbackRegistry struct {
	mu           sync.Mutex
	entries      map[uintptr]callbackEntry
	byReplaceKey map[string]uintptr
	nextID       uintptr
}

func newCallbackRegistry() *callbackRegistry {
	return &callbackRegistry{
		entries:      make(map[uintptr]callbackEntry),
		byReplaceKey: make(map[string]uintptr),
		nextID:       1,
	}
}

func buildCallbackEntry(service, method string, payload []byte, cb pluginapi.CallbackHandler) callbackEntry {
	entry := callbackEntry{handler: cb}
	switch service {
	case pluginapi.ServiceUI:
		switch method {
		case pluginapi.MethodUIPickFiles, pluginapi.MethodUIChooseSaveDestination:
			entry.oneShot = true
		case pluginapi.MethodUIShowModalDialog:
			entry.isModal = true
			var req pluginapi.ShowModalDialogRequest
			if err := json.Unmarshal(payload, &req); err == nil {
				if req.ID != "" {
					entry.replaceKey = "modal:" + req.ID
				}
				if len(req.Buttons) > 0 {
					entry.keepOpenButtons = make(map[string]bool, len(req.Buttons))
					for _, b := range req.Buttons {
						if b.KeepOpen {
							entry.keepOpenButtons[b.ID] = true
						}
					}
				}
			}
		}

	case pluginapi.ServiceEditor:
		switch method {
		case pluginapi.MethodEditorSetToolbar:
			var req pluginapi.SetEditorToolbarRequest
			if err := json.Unmarshal(payload, &req); err == nil {
				if req.ID != "" {
					entry.replaceKey = "editor_toolbar:" + req.ID
				} else if req.LanguageID != "" || req.DocumentID != "" {
					entry.replaceKey = "editor_toolbar:" + req.LanguageID + ":" + req.DocumentID
				}
			}
		case pluginapi.MethodEditorSetGutterMarkers:
			var req pluginapi.SetGutterMarkersRequest
			if err := json.Unmarshal(payload, &req); err == nil {
				entry.replaceKey = "gutter:" + req.Namespace + ":" + req.Path
			}
		}

	case pluginapi.ServiceViews:
		switch method {
		case pluginapi.MethodViewRegisterToolWindow:
			var req pluginapi.RegisterToolWindowRequest
			if err := json.Unmarshal(payload, &req); err == nil && req.ID != "" {
				entry.replaceKey = "tool_window:" + req.ID
			}
		case pluginapi.MethodViewOpenEditorTab:
			entry.isEditorTab = true
			var req pluginapi.OpenEditorTabRequest
			if err := json.Unmarshal(payload, &req); err == nil && req.ID != "" {
				entry.replaceKey = "editor_tab:" + req.ID
			}
		}
	}
	return entry
}

// evictForHostCall removes stored callbacks when the plugin explicitly closes or clears a surface.
func (r *callbackRegistry) evictForHostCall(service, method string, payload []byte, hasCB bool) {
	if len(payload) == 0 {
		return
	}
	var key string
	switch service {
	case pluginapi.ServiceUI:
		if method == pluginapi.MethodUICloseModalDialog {
			var req pluginapi.CloseModalDialogRequest
			if err := json.Unmarshal(payload, &req); err == nil && req.ID != "" {
				key = "modal:" + req.ID
			}
		}
	case pluginapi.ServiceViews:
		if method == pluginapi.MethodViewCloseEditorTab {
			var req pluginapi.CloseEditorTabRequest
			if err := json.Unmarshal(payload, &req); err == nil && req.ID != "" {
				key = "editor_tab:" + req.ID
			}
		}
	case pluginapi.ServiceEditor:
		if !hasCB {
			switch method {
			case pluginapi.MethodEditorSetToolbar:
				var req pluginapi.SetEditorToolbarRequest
				if err := json.Unmarshal(payload, &req); err == nil {
					if req.ID != "" {
						key = "editor_toolbar:" + req.ID
					} else if req.LanguageID != "" || req.DocumentID != "" {
						key = "editor_toolbar:" + req.LanguageID + ":" + req.DocumentID
					}
				}
			case pluginapi.MethodEditorSetGutterMarkers:
				var req pluginapi.SetGutterMarkersRequest
				if err := json.Unmarshal(payload, &req); err == nil {
					key = "gutter:" + req.Namespace + ":" + req.Path
				}
			}
		}
	}
	if key == "" {
		return
	}
	r.mu.Lock()
	if oldID, ok := r.byReplaceKey[key]; ok {
		delete(r.entries, oldID)
		delete(r.byReplaceKey, key)
	}
	r.mu.Unlock()
}

// register inserts a new callback and returns its ID along with any superseded callback ID
// (which should be evicted once the host call succeeds via commitReplace).
func (r *callbackRegistry) register(service, method string, payload []byte, cb pluginapi.CallbackHandler) (id uintptr, prevID uintptr, replaceKey string) {
	if cb == nil {
		return 0, 0, ""
	}
	entry := buildCallbackEntry(service, method, payload, cb)
	r.mu.Lock()
	id = r.nextID
	r.nextID++
	r.entries[id] = entry
	if entry.replaceKey != "" {
		prevID = r.byReplaceKey[entry.replaceKey]
		r.byReplaceKey[entry.replaceKey] = id
		replaceKey = entry.replaceKey
	}
	r.mu.Unlock()
	return id, prevID, replaceKey
}

// commitReplace evicts the superseded callback ID after a replacement-style host call succeeds.
func (r *callbackRegistry) commitReplace(prevID uintptr) {
	if prevID == 0 {
		return
	}
	r.mu.Lock()
	delete(r.entries, prevID)
	r.mu.Unlock()
}

// rollback removes a newly registered callback when the host call fails, restoring prevID if any.
func (r *callbackRegistry) rollback(id, prevID uintptr, replaceKey string) {
	if id == 0 {
		return
	}
	r.mu.Lock()
	delete(r.entries, id)
	if replaceKey != "" && r.byReplaceKey[replaceKey] == id {
		if prevID != 0 {
			r.byReplaceKey[replaceKey] = prevID
		} else {
			delete(r.byReplaceKey, replaceKey)
		}
	}
	r.mu.Unlock()
}

// lookupAndEvict retrieves the handler for id and evicts it when one-shot, closed modal, or closed editor tab.
func (r *callbackRegistry) lookupAndEvict(id uintptr, inBytes []byte) (pluginapi.CallbackHandler, bool) {
	r.mu.Lock()
	entry, ok := r.entries[id]
	if ok {
		evict := entry.oneShot
		if entry.isModal {
			var mres pluginapi.ModalDialogResult
			if err := json.Unmarshal(inBytes, &mres); err == nil {
				if mres.Cancelled || !entry.keepOpenButtons[mres.ButtonID] {
					evict = true
				}
			}
		} else if entry.isEditorTab {
			var vev pluginapi.ViewEvent
			if err := json.Unmarshal(inBytes, &vev); err == nil && vev.EventType == pluginapi.ViewEventClosed {
				evict = true
			}
		}
		if evict {
			delete(r.entries, id)
			if entry.replaceKey != "" && r.byReplaceKey[entry.replaceKey] == id {
				delete(r.byReplaceKey, entry.replaceKey)
			}
		}
	}
	r.mu.Unlock()
	if !ok || entry.handler == nil {
		return nil, false
	}
	return entry.handler, true
}

func (r *callbackRegistry) clear() {
	r.mu.Lock()
	clear(r.entries)
	clear(r.byReplaceKey)
	r.mu.Unlock()
}

func (r *callbackRegistry) len() int {
	r.mu.Lock()
	n := len(r.entries)
	r.mu.Unlock()
	return n
}
