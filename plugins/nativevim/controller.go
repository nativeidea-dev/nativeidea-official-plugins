package main

import (
	"fmt"
	"strings"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/nativevim/internal/vim"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/nativevim/internal/vim/engine"
	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"
)

const (
	nativeVimPluginID      = "nativeidea.vim"
	nativeVimPluginName    = "NativeVim"
	nativeVimPluginVersion = "0.1.0"
	nativeVimToggleAction  = "nativeidea.vim.toggle"
	nativeVimStatusID      = "nativeidea.vim.mode"
	nativeVimInterceptorID = "nativeidea.vim.keys"
	nativeVimSearchHL      = "nativevim.search"
)

type vimController struct {
	client *pluginapi.Client
	eng    *engine.Engine

	enabled        bool
	lastStatusText string
	lastCaretShape string
}

func newVimController(client *pluginapi.Client) *vimController {
	eng := engine.New(engine.Options{
		TabWidth:         4,
		HardTabs:         false,
		IncSearch:        true,
		NormalCaretShape: pluginapi.CaretShapeBlock,
		UseHostPrompt:    true,
	})
	return &vimController{
		client:  client,
		eng:     eng,
		enabled: true,
	}
}

func (c *vimController) activate() error {
	c.loadConfig()

	// 1. Register Toggle NativeVim action
	if _, err := c.client.RegisterAction(pluginapi.RegisterActionRequest{
		ID:          nativeVimToggleAction,
		Title:       "Toggle NativeVim",
		Menu:        "Tools",
		Description: "Enable or disable NativeVim modal editing",
		Keywords:    []string{"vim", "ideavim", "nativevim", "modal"},
	}, func(ev pluginapi.ActionInvokeEvent) (pluginapi.ActionInvokeResult, error) {
		c.toggleEnabled()
		state := "enabled"
		if !c.enabled {
			state = "disabled"
		}
		return pluginapi.ActionInvokeResult{OK: true, Message: "NativeVim " + state}, nil
	}); err != nil {
		return err
	}

	// 2. Register Editor › Vim (NativeVim) settings page
	if _, err := c.client.RegisterSettingsPage(pluginapi.RegisterSettingsPageRequest{
		ID:          "vim",
		Title:       "Editor › Vim (NativeVim)",
		Description: "Configure NativeVim modal editing behavior, caret shape, search, and clipboard.",
		Fields: []pluginapi.SettingsField{
			{Key: "enabled", Type: pluginapi.FieldBool, Label: "Enable NativeVim", Default: true},
			{Key: "caret_style", Type: pluginapi.FieldSelect, Label: "Normal Mode Caret Shape", Default: pluginapi.CaretShapeBlock, Options: []string{pluginapi.CaretShapeBlock, pluginapi.CaretShapeUnderline, pluginapi.CaretShapeBeam}},
			{Key: "clipboard", Type: pluginapi.FieldSelect, Label: "System Clipboard Integration", Default: "default", Options: []string{"default", "unnamed", "unnamedplus"}},
			{Key: "ignorecase", Type: pluginapi.FieldBool, Label: "Ignore Case in Search", Default: false},
			{Key: "smartcase", Type: pluginapi.FieldBool, Label: "Smart Case in Search", Default: false},
			{Key: "incsearch", Type: pluginapi.FieldBool, Label: "Incremental Search Highlights", Default: true},
		},
	}); err != nil {
		return err
	}

	// 3. Register single-entry editor key interceptor
	if _, err := c.client.RegisterKeyInterceptor(pluginapi.RegisterKeyInterceptorRequest{
		ID:               nativeVimInterceptorID,
		CapturePrintable: c.enabled && c.eng.Mode() != engine.ModeInsert,
		InsertKeys:       c.eng.InsertMappingLeadKeys(),
	}, c.handleKeyEvent); err != nil {
		return err
	}

	// 4. Publish initial status bar mode & caret shape
	c.syncStatusAndCaret(true)
	return nil
}

func (c *vimController) deactivate() {
	c.eng.ResetToNormal()
	c.lastStatusText = ""
	c.lastCaretShape = ""
}

func (c *vimController) loadConfig() {
	rc := vim.ReadRCFile()
	opts := c.eng.Options()

	if resp, err := c.client.GetSetting("enabled"); err == nil && resp.Found {
		if b, ok := resp.Value.(bool); ok {
			c.enabled = b
		}
	}
	if resp, err := c.client.GetSetting("caret_style"); err == nil && resp.Found {
		if s, ok := resp.Value.(string); ok && s != "" {
			opts.NormalCaretShape = s
		}
	}
	if resp, err := c.client.GetSetting("clipboard"); err == nil && resp.Found {
		if s, ok := resp.Value.(string); ok {
			switch s {
			case "unnamed":
				rc.Clipboard.Unnamed = true
			case "unnamedplus":
				rc.Clipboard.UnnamedPlus = true
			}
		}
	}
	if resp, err := c.client.GetSetting("ignorecase"); err == nil && resp.Found {
		if b, ok := resp.Value.(bool); ok {
			opts.IgnoreCase = b
		}
	}
	if resp, err := c.client.GetSetting("smartcase"); err == nil && resp.Found {
		if b, ok := resp.Value.(bool); ok {
			opts.SmartCase = b
		}
	}
	if resp, err := c.client.GetSetting("incsearch"); err == nil && resp.Found {
		if b, ok := resp.Value.(bool); ok {
			opts.IncSearch = b
		}
	}

	c.eng.SetOptions(opts)
	c.eng.SetRC(rc)
}

func (c *vimController) toggleEnabled() {
	c.enabled = !c.enabled
	_ = c.client.SetSetting("enabled", c.enabled)
	if !c.enabled {
		c.eng.ResetToNormal()
		_ = c.client.SetKeyInterceptorMode(pluginapi.SetKeyInterceptorModeRequest{
			ID:               nativeVimInterceptorID,
			CapturePrintable: false,
			InsertKeys:       nil,
			UpdateInsertKeys: true,
		})
	} else {
		c.eng.ResetToNormal()
		_ = c.client.SetKeyInterceptorMode(pluginapi.SetKeyInterceptorModeRequest{
			ID:               nativeVimInterceptorID,
			CapturePrintable: true,
			InsertKeys:       c.eng.InsertMappingLeadKeys(),
			UpdateInsertKeys: true,
		})
	}
	c.syncStatusAndCaret(true)
}

func (c *vimController) handleKeyEvent(ev pluginapi.EditorKeyEvent) (pluginapi.EditorKeyResponse, error) {
	if !c.enabled {
		capFalse := false
		return pluginapi.EditorKeyResponse{Consumed: false, CapturePrintable: &capFalse}, nil
	}

	doc := engine.DocState{
		ID:       ev.Document.ID,
		Text:     ev.Document.Text,
		Caret:    ev.Document.CaretOffsetUTF8,
		ReadOnly: ev.ReadOnly || ev.Document.ReadOnly,
	}
	key := engine.KeyInput{
		Key:   ev.Key,
		Text:  ev.Text,
		Ctrl:  ev.Modifiers.Ctrl,
		Shift: ev.Modifiers.Shift,
		Alt:   ev.Modifiers.Alt,
		Meta:  ev.Modifiers.Meta,
	}

	res := c.eng.HandleKey(doc, key)
	c.applyStepResult(ev.Document, res)

	capPrintable := res.CapturePrintable
	return pluginapi.EditorKeyResponse{
		Consumed:         res.Consumed,
		CapturePrintable: &capPrintable,
	}, nil
}

func (c *vimController) applyStepResult(doc pluginapi.EditorDocumentSnapshot, res engine.StepResult) {
	// 1. Apply document edits (version-checked, atomic undo step) OR selection/caret update.
	if res.TextChanged && len(res.Edits) > 0 {
		apiEdits := make([]pluginapi.EditorTextEdit, 0, len(res.Edits))
		for _, ed := range res.Edits {
			s, e := ed.Start, ed.End
			apiEdits = append(apiEdits, pluginapi.EditorTextEdit{
				StartOffsetUTF8: &s,
				EndOffsetUTF8:   &e,
				Text:            ed.Text,
			})
		}
		caret := res.Caret
		editReq := pluginapi.ApplyEditRequest{
			DocumentID:      doc.ID,
			ExpectedVersion: doc.Version,
			Edits:           apiEdits,
			CaretOffsetUTF8: &caret,
			RevealCaret:     res.RevealCaret,
		}
		if len(res.Selections) > 0 {
			editReq.Selections = utf8SelectionsToAPI(res.NewText, res.Selections)
			editReq.CaretOffsetUTF8 = nil
		}
		_, _ = c.client.ApplyEdit(editReq)
	} else if len(res.Selections) > 0 {
		_, _ = c.client.SetSelection(pluginapi.SetSelectionRequest{
			DocumentID:      doc.ID,
			ExpectedVersion: doc.Version,
			Selections:      utf8SelectionsToAPI(doc.Text, res.Selections),
			RevealCaret:     res.RevealCaret,
		})
	} else if res.Caret != doc.CaretOffsetUTF8 || len(doc.Selections) > 1 ||
		(len(doc.Selections) == 1 && doc.Selections[0].Anchor != doc.Selections[0].Head) {
		caret := res.Caret
		_, _ = c.client.SetSelection(pluginapi.SetSelectionRequest{
			DocumentID:      doc.ID,
			ExpectedVersion: doc.Version,
			CaretOffsetUTF8: &caret,
			RevealCaret:     res.RevealCaret,
		})
	}

	// 2. Search / visual highlights
	if res.UpdateHighlights {
		c.publishHighlights(doc.ID, res.Highlights)
	}

	// 3. Clipboard write / async read
	if res.ClipboardWrite != nil {
		_ = c.client.WriteClipboard(*res.ClipboardWrite)
	}
	if res.NeedClipboardRead {
		regName := res.ClipboardReadReg
		after := res.ClipboardPasteAfter
		insMode := res.ClipboardInsertMode
		_, _ = c.client.ReadClipboardAsync(func(text string) error {
			curDocResp, err := c.client.ActiveDocument()
			if err != nil || !curDocResp.HasDocument || curDocResp.Document == nil {
				return nil
			}
			curDoc := *curDocResp.Document
			pasteRes := c.eng.CompleteClipboardPaste(engine.DocState{
				ID:       curDoc.ID,
				Text:     curDoc.Text,
				Caret:    curDoc.CaretOffsetUTF8,
				ReadOnly: curDoc.ReadOnly,
			}, text, regName, after, insMode)
			c.applyStepResult(curDoc, pasteRes)
			return nil
		})
	}

	// 4. Host commands (undo, redo, pageUp/Down, indent/outdent)
	if res.HostCommand != "" {
		_, _ = c.client.DocumentCommand(res.HostCommand)
	}

	// 5. Ex actions (:w, :wa, :q, :qa, :wq, :x, :action <id>)
	if res.ExAction != nil {
		c.dispatchExAction(res.ExAction)
	}

	// 6. Inline Ex / Search prompt (:, /, ?)
	if res.OpenPrompt != nil {
		c.openPrompt(*res.OpenPrompt)
	}

	// 7. Sync status bar indicator & caret shape
	c.syncStatusAndCaret(false)
}

func (c *vimController) dispatchExAction(act *engine.ExAction) {
	switch act.Kind {
	case engine.ExSave:
		_, _ = c.client.DocumentCommand(pluginapi.DocCmdSave)
	case engine.ExSaveAll:
		_, _ = c.client.DocumentCommand(pluginapi.DocCmdSaveAll)
	case engine.ExClose:
		_, _ = c.client.DocumentCommand(pluginapi.DocCmdClose)
	case engine.ExCloseAll:
		_, _ = c.client.DocumentCommand(pluginapi.DocCmdCloseAll)
	case engine.ExSaveAndClose:
		_, _ = c.client.DocumentCommand(pluginapi.DocCmdSaveAndClose)
	case engine.ExIDEAction:
		_, _ = c.client.ExecuteAction(act.ActionID, "editor")
	}
}

func (c *vimController) openPrompt(spec engine.PromptSpec) {
	_, _ = c.client.OpenPrompt(pluginapi.OpenPromptRequest{
		ID:           spec.ID,
		Prefix:       spec.Prefix,
		InitialValue: spec.InitialValue,
	}, func(ev pluginapi.PromptEvent) (pluginapi.PromptResult, error) {
		docResp, err := c.client.ActiveDocument()
		if err != nil || !docResp.HasDocument || docResp.Document == nil {
			return pluginapi.PromptResult{Close: true}, nil
		}
		curDoc := *docResp.Document
		state := engine.DocState{
			ID:       curDoc.ID,
			Text:     curDoc.Text,
			Caret:    curDoc.CaretOffsetUTF8,
			ReadOnly: curDoc.ReadOnly,
		}

		switch ev.EventType {
		case pluginapi.PromptEventChange:
			if (ev.Prefix == "/" || ev.Prefix == "?") && c.eng.Options().IncSearch {
				hls, err := c.eng.PreviewSearch(state, ev.Value)
				if err != nil {
					return pluginapi.PromptResult{Close: false, Error: err.Error()}, nil
				}
				c.publishHighlights(curDoc.ID, hls)
			}
			return pluginapi.PromptResult{Close: false}, nil

		case pluginapi.PromptEventSubmit:
			step := c.eng.SubmitPrompt(state, ev.Prefix, ev.Value)
			if step.ExAction != nil && step.ExAction.Kind == engine.ExError {
				return pluginapi.PromptResult{Close: false, Error: step.ExAction.Error}, nil
			}
			if step.ExAction != nil && step.ExAction.Kind == engine.ExIDEAction {
				actResp, _ := c.client.ExecuteAction(step.ExAction.ActionID, "editor")
				if !actResp.Executed {
					return pluginapi.PromptResult{
						Close: false,
						Error: fmt.Sprintf("Unknown action: %s", step.ExAction.ActionID),
					}, nil
				}
				// Already executed above; clear so applyStepResult doesn't double-execute.
				step.ExAction = nil
			}
			c.applyStepResult(curDoc, step)
			return pluginapi.PromptResult{Close: true}, nil

		case pluginapi.PromptEventCancel:
			return pluginapi.PromptResult{Close: true}, nil
		}
		return pluginapi.PromptResult{Close: true}, nil
	})
}

func (c *vimController) publishHighlights(docID string, hls []engine.Highlight) {
	ranges := make([]pluginapi.EditorHighlightRange, 0, len(hls))
	for _, h := range hls {
		s, e := h.Start, h.End
		role := "searchMatch"
		if h.Current {
			role = "currentSearchMatch"
		}
		ranges = append(ranges, pluginapi.EditorHighlightRange{
			StartOffsetUTF8: &s,
			EndOffsetUTF8:   &e,
			Role:            role,
		})
	}
	_, _ = c.client.SetHighlights(pluginapi.SetHighlightsRequest{
		Namespace:  nativeVimSearchHL,
		DocumentID: docID,
		Ranges:     ranges,
	})
}

func (c *vimController) syncStatusAndCaret(force bool) {
	statusText := "VIM OFF"
	caretShape := pluginapi.CaretShapeBeam
	if c.enabled {
		statusText = strings.TrimSpace(c.eng.StatusLabel())
		caretShape = c.eng.Mode().CaretShape(c.eng.Options().NormalCaretShape)
	}
	if force || statusText != c.lastStatusText {
		c.lastStatusText = statusText
		_, _ = c.client.SetStatusBarItem(pluginapi.SetStatusBarItemRequest{
			ID:       nativeVimStatusID,
			Text:     statusText,
			Tooltip:  "NativeVim mode (click to toggle)",
			ActionID: nativeVimToggleAction,
		})
	}
	if force || caretShape != c.lastCaretShape {
		c.lastCaretShape = caretShape
		_, _ = c.client.SetCaretShape(caretShape)
	}
}

func utf8SelectionsToAPI(text string, sels []engine.SelectionRange) []pluginapi.EditorSelection {
	idx := engine.BuildLineIndex(text)
	out := make([]pluginapi.EditorSelection, 0, len(sels))
	for _, s := range sels {
		a := idx.PositionOf(s.Anchor)
		h := idx.PositionOf(s.Head)
		out = append(out, pluginapi.EditorSelection{
			Anchor: pluginapi.EditorPosition{Line: a.Line, Column: a.Column},
			Head:   pluginapi.EditorPosition{Line: h.Line, Column: h.Column},
		})
	}
	return out
}
