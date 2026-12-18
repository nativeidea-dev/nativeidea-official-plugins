package main

import (
	"encoding/json"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

type fakeHostCaller struct {
	calls        []string
	keyCB        pluginapi.CallbackHandler
	toggleCB     pluginapi.CallbackHandler
	statusText   string
	caretShape   string
	lastEdit     *pluginapi.ApplyEditRequest
	lastPrompt   *pluginapi.OpenPromptRequest
	lastDocCmd   string
	settings     map[string]any
	activeDoc    pluginapi.EditorDocumentSnapshot
}

func (f *fakeHostCaller) InvokeHost(service, method string, payload []byte, cb pluginapi.CallbackHandler) (pluginapi.Handle, []byte, error) {
	f.calls = append(f.calls, service+"."+method)
	switch service + "." + method {
	case pluginapi.ServiceActions + "." + pluginapi.MethodActionRegister:
		f.toggleCB = cb
	case pluginapi.ServiceEditor + "." + pluginapi.MethodEditorRegisterKeyInterceptor:
		f.keyCB = cb
	case pluginapi.ServiceViews + "." + pluginapi.MethodViewSetStatusBarItem:
		var req pluginapi.SetStatusBarItemRequest
		_ = json.Unmarshal(payload, &req)
		f.statusText = req.Text
	case pluginapi.ServiceEditor + "." + pluginapi.MethodEditorSetCaretShape:
		var req pluginapi.SetCaretShapeRequest
		_ = json.Unmarshal(payload, &req)
		f.caretShape = req.Shape
	case pluginapi.ServiceEditor + "." + pluginapi.MethodEditorApplyEdit:
		var req pluginapi.ApplyEditRequest
		_ = json.Unmarshal(payload, &req)
		f.lastEdit = &req
		out, _ := json.Marshal(pluginapi.ApplyEditResponse{Applied: true, Version: req.ExpectedVersion + 1})
		return 1, out, nil
	case pluginapi.ServiceEditor + "." + pluginapi.MethodEditorOpenPrompt:
		var req pluginapi.OpenPromptRequest
		_ = json.Unmarshal(payload, &req)
		f.lastPrompt = &req
	case pluginapi.ServiceEditor + "." + pluginapi.MethodEditorDocumentCommand:
		var req pluginapi.DocumentCommandRequest
		_ = json.Unmarshal(payload, &req)
		f.lastDocCmd = req.Command
		out, _ := json.Marshal(pluginapi.DocumentCommandResponse{OK: true})
		return 1, out, nil
	case pluginapi.ServiceEditor + "." + pluginapi.MethodEditorActiveDocument:
		out, _ := json.Marshal(pluginapi.ActiveDocumentResponse{HasDocument: true, Document: &f.activeDoc})
		return 1, out, nil
	case pluginapi.ServiceSettings + "." + pluginapi.MethodSettingsGet:
		var req pluginapi.GetSettingRequest
		_ = json.Unmarshal(payload, &req)
		if val, ok := f.settings[req.Key]; ok {
			out, _ := json.Marshal(pluginapi.GetSettingResponse{Found: true, Value: val})
			return 1, out, nil
		}
		out, _ := json.Marshal(pluginapi.GetSettingResponse{Found: false})
		return 1, out, nil
	case pluginapi.ServiceSettings + "." + pluginapi.MethodSettingsSet:
		var req pluginapi.SetSettingRequest
		_ = json.Unmarshal(payload, &req)
		if f.settings == nil {
			f.settings = map[string]any{}
		}
		f.settings[req.Key] = req.Value
	}
	return pluginapi.Handle(len(f.calls)), nil, nil
}

func TestVimControllerActivateToggleAndModalEditing(t *testing.T) {
	host := &fakeHostCaller{
		activeDoc: pluginapi.EditorDocumentSnapshot{
			ID:      "doc1",
			Text:    "alpha beta\nline2\n",
			Version: 1,
		},
	}
	ctrl := newVimController(pluginapi.NewClient(host))
	if err := ctrl.activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if host.statusText != "NORMAL" || host.caretShape != pluginapi.CaretShapeBlock {
		t.Fatalf("initial status=%q caret=%q, want NORMAL/block", host.statusText, host.caretShape)
	}
	if host.keyCB == nil || host.toggleCB == nil {
		t.Fatal("expected key interceptor and toggle callbacks to be registered")
	}

	// Press 'i' to enter Insert mode -> beam caret, CapturePrintable=false.
	resp, err := ctrl.handleKeyEvent(pluginapi.EditorKeyEvent{
		Key:      "i",
		Text:     "i",
		Document: host.activeDoc,
	})
	if err != nil {
		t.Fatalf("handleKeyEvent(i): %v", err)
	}
	if !resp.Consumed || resp.CapturePrintable == nil || *resp.CapturePrintable {
		t.Fatalf("unexpected insert transition response: %+v", resp)
	}
	if host.statusText != "INSERT" || host.caretShape != pluginapi.CaretShapeBeam {
		t.Fatalf("insert status=%q caret=%q, want INSERT/beam", host.statusText, host.caretShape)
	}

	// Press Escape to return to Normal mode.
	resp, err = ctrl.handleKeyEvent(pluginapi.EditorKeyEvent{
		Key:      "escape",
		Document: host.activeDoc,
	})
	if err != nil || !resp.Consumed || resp.CapturePrintable == nil || !*resp.CapturePrintable {
		t.Fatalf("unexpected escape response: %+v, err=%v", resp, err)
	}
	if host.statusText != "NORMAL" || host.caretShape != pluginapi.CaretShapeBlock {
		t.Fatalf("normal status=%q caret=%q, want NORMAL/block", host.statusText, host.caretShape)
	}

	// Press 'x' to delete character under caret.
	_, err = ctrl.handleKeyEvent(pluginapi.EditorKeyEvent{
		Key:      "x",
		Text:     "x",
		Document: host.activeDoc,
	})
	if err != nil || host.lastEdit == nil || len(host.lastEdit.Edits) == 0 {
		t.Fatalf("expected ApplyEdit for 'x', lastEdit=%+v, err=%v", host.lastEdit, err)
	}

	// Toggle off -> VIM OFF + beam caret.
	if _, err := host.toggleCB(nil); err != nil {
		t.Fatalf("toggle off: %v", err)
	}
	if host.statusText != "VIM OFF" || host.caretShape != pluginapi.CaretShapeBeam {
		t.Fatalf("disabled status=%q caret=%q, want VIM OFF/beam", host.statusText, host.caretShape)
	}
	ctrl.deactivate()
}
