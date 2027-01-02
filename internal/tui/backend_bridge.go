package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"nowt/internal/backend"
	"nowt/internal/models"
	"nowt/internal/session"

	tea "charm.land/bubbletea/v2"
)

func (m *Model) attachBackend(b backend.Backend, url string) {
	m.detachBackend()
	m.Backend = b
	m.BackendName = b.Name()
	m.BackendURL = url
	m.BackendUsage = backendUsage{}

	if m.program != nil {
		ctx, cancel := context.WithCancel(context.Background())
		m.backendStop = cancel
		p := m.program
		evCh := b.Events()
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case ev := <-evCh:
					p.Send(backendEventMsg{Ev: ev})
				}
			}
		}()
	}
}

func (m *Model) detachBackend() {
	if m.backendStop != nil {
		m.backendStop()
		m.backendStop = nil
	}
	if m.Backend != nil {
		_ = m.Backend.Close()
		m.Backend = nil
	}
	m.BackendName = "native"
	m.BackendURL = ""
	m.BackendUsage = backendUsage{}
}

// backendCaps reports the active backend capabilities. Native (nil backend) supports everything.
func (m *Model) backendCaps() backend.Capabilities {
	if m.Backend == nil {
		return backend.Capabilities{SupportsUndo: true, SupportsContextEdit: true, SupportsPlanMode: true, SupportsPermissions: true, SupportsModels: true, SupportsSteer: true, SupportsQueue: true, SupportsDiff: true}
	}
	return m.Backend.Capabilities()
}

// backendFeatureNotice reports why a native-only feature is unavailable on this backend.
func (m *Model) backendFeatureNotice(feature string) {
	name := m.BackendName
	if name == "" && m.Backend != nil {
		name = m.Backend.Name()
	}
	if name == "" {
		name = "current"
	}
	m.Doc.AppendNotice(fmt.Sprintf("%s is not available on the %s backend (native-only).", feature, name), false)
	m.followBottom()
}

func (m *Model) replayBackendTimeline(entries []backend.TimelineEntry) {
	m.TurnCount = 0
	for _, e := range entries {
		switch e.Kind {
		case "user":
			m.TurnCount++
			m.Doc.AppendUserBand(e.Text, m.TurnCount)
		case "assistant":
			m.Doc.AppendReply(e.Text)
		case "tool":
			cmd := e.Command
			if cmd == "" {
				cmd = e.ToolName
			}
			m.Doc.AppendCommand(cmd, e.Output, e.ExitCode)
		}
	}
	m.followBottom()
}

func (m *Model) handleBackendEvent(ev backend.Event) (tea.Model, tea.Cmd) {
	switch ev.Kind {
	case backend.EventTextDelta:
		m.handleAgentEvent("stream", map[string]any{
			"event": "response.output_text.delta",
			"data":  map[string]any{"delta": ev.Text},
		})
		return m, nil

	case backend.EventThinkingDelta:
		m.handleAgentEvent("stream", map[string]any{
			"event": "response.reasoning_summary_text.delta",
			"data":  map[string]any{"delta": ev.Text},
		})
		return m, nil

	case backend.EventToolStart:
		args := ev.Args
		if args == nil {
			args = map[string]any{}
		}
		m.handleAgentEvent("tool_start", map[string]any{
			"name": ev.ToolName,
			"args": args,
		})
		return m, nil

	case backend.EventToolEnd:
		args := ev.Args
		if args == nil {
			args = map[string]any{}
		}
		m.handleAgentEvent("tool_end", map[string]any{
			"name":   ev.ToolName,
			"args":   args,
			"exit":   ev.ExitCode,
			"result": fmt.Sprintf("%s\n[exit %d]", strings.TrimSpace(ev.Result), ev.ExitCode),
		})
		return m, nil

	case backend.EventPermissionAsked:
		if ev.Permission != nil && m.Backend != nil {
			req := ev.Permission
			sub := req.Action
			if req.Message != "" {
				sub = req.Action + " — " + req.Message
			}
			if len(req.Resources) > 0 && req.Message == "" {
				sub += ": " + strings.Join(req.Resources, ", ")
			}
			b := m.Backend
			opts := []SelectOption{
				{ID: "once", Label: "Allow once", Tag: "once"},
				{ID: "always", Label: "Always allow", Tag: "always"},
				{ID: "reject", Label: "Deny", Tag: "reject"},
			}
			m.Modal = NewSelectModal("permission", "Permission requested", sub, opts, false, func(act ModalAction) {
				decision := "reject"
				if act.Confirmed && act.Option != nil {
					decision = act.Option.ID
				}
				go func() {
					_ = b.ReplyPermission(context.Background(), req.ID, decision)
				}()
			})
		}
		return m, nil

	case backend.EventUsage:
		m.BackendUsage.InputTokens = ev.InputTokens
		m.BackendUsage.OutputTokens = ev.OutputTokens
		m.BackendUsage.CachedTokens = ev.CachedTokens
		if ev.ContextWindow > 0 {
			m.BackendUsage.ContextWindow = ev.ContextWindow
		}
		if ev.CostUSD > 0 {
			m.BackendUsage.CostUSD = ev.CostUSD
		}
		return m, nil

	case backend.EventSessionRenamed:
		if strings.TrimSpace(ev.Title) != "" {
			m.SessionTitle = ev.Title
		}
		return m, nil

	case backend.EventNotice:
		m.Doc.AppendNotice(ev.Text, ev.OK)
		m.followBottom()
		return m, nil

	case backend.EventTurnDone:
		return m.Update(turnDoneMsg{
			Status:  ev.Status,
			Summary: ev.Summary,
			Err:     ev.Err,
			Dur:     ev.Duration,
		})
	}
	return m, nil
}

// openBackendModeModal offers the two agent-loop modes from the composer meta row:
// FreeHand (the native one-shell-tool loop) and OpenCode (a local OpenCode server).
func (m *Model) openBackendModeModal() tea.Cmd {
	active := "freehand"
	if m.Backend != nil {
		active = "opencode"
	}
	opts := []SelectOption{
		{ID: "freehand", Label: "FreeHand", Detail: "Native nowt loop: one shell tool, nowt own transcript", Tag: ""},
		{ID: "opencode", Label: "OpenCode", Detail: "Drive a local OpenCode server over HTTP + SSE", Tag: ""},
	}
	for i := range opts {
		if opts[i].ID == active {
			opts[i].Tag = "active"
		}
	}
	m.Modal = NewSelectModal("backend_mode", "Agent loop mode", "Backend: "+m.backendModeLabel(), opts, false, func(act ModalAction) {
		if !act.Confirmed && act.Option == nil {
			return
		}
		choice := ""
		if act.Option != nil {
			choice = act.Option.ID
		} else if act.Text != "" {
			choice = strings.ToLower(strings.TrimSpace(act.Text))
		}
		switch choice {
		case "freehand":
			if m.Backend == nil {
				m.Doc.AppendNotice("Already on FreeHand mode.", true)
				m.followBottom()
				return
			}
			_ = m.handleBackendCommand("native")
		case "opencode":
			if m.Backend != nil {
				m.Doc.AppendNotice("Already on OpenCode mode.", true)
				m.followBottom()
				return
			}
			_ = m.handleBackendCommand("opencode")
		}
	})
	return nil
}
func (m *Model) handleBackendCommand(args string) tea.Cmd {
	fields := strings.Fields(strings.TrimSpace(args))
	if len(fields) == 0 || strings.EqualFold(fields[0], "status") {
		if m.Backend == nil {
			m.Doc.AppendNotice("Backend: native (Nowt FreeHand loop). Switch with /backend opencode [url].", true)
		} else {
			msg := fmt.Sprintf("Backend: %s (%s) · session %s", m.Backend.Name(), m.BackendURL, m.activeSessionID())
			m.Doc.AppendNotice(msg, true)
		}
		m.followBottom()
		return nil
	}

	target := strings.ToLower(fields[0])
	switch target {
	case "native":
		if m.Backend == nil {
			m.Doc.AppendNotice("Already on native backend.", true)
			m.followBottom()
			return nil
		}
		m.detachBackend()
		_ = session.SaveSetting("backend", "native")
		m.Doc.AppendNotice("Switched backend to native (Nowt FreeHand loop).", true)
		m.followBottom()
		return nil

	case "opencode":
		explicitURL := ""
		if len(fields) > 1 {
			explicitURL = fields[1]
		} else {
			settings := session.LoadSettings()
			explicitURL, _ = settings["opencode_url"].(string)
		}
		resolvedURL, err := backend.DiscoverOpenCodeURL(explicitURL)
		if err != nil {
			m.Doc.AppendNotice("OpenCode backend unavailable: "+err.Error(), false)
			m.followBottom()
			return nil
		}
		sm := backend.LoadSessionMap("")
		shortID := filepath.Base(m.SessDir)
		oc := backend.NewOpenCodeBackend(backend.OpenCodeConfig{
			BaseURL:    resolvedURL,
			Password:   backend.DiscoverOpenCodePassword(""),
			Workdir:    m.CWD,
			ShortID:    shortID,
			SessionMap: sm,
			MintID:     func() string { return session.NewSessionID(session.SessionsDir()) },
		})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err = oc.Start(ctx)
		cancel()
		if err != nil {
			m.Doc.AppendNotice("Failed connecting to OpenCode ("+resolvedURL+"): "+err.Error(), false)
			m.followBottom()
			return nil
		}
		m.attachBackend(oc, resolvedURL)
		_ = session.SaveSetting("backend", "opencode")
		_, pName, mid, _, eff := oc.ModelDisplay()
		info := fmt.Sprintf("Connected to OpenCode backend (%s) · session %s", resolvedURL, oc.SessionID())
		if mid != "" {
			info += fmt.Sprintf(" · %s (%s", mid, pName)
			if eff != "" {
				info += " · " + eff
			}
			info += ")"
		}
		m.Doc.AppendNotice(info, true)
		m.followBottom()
		return nil

	default:
		m.Doc.AppendNotice("Usage: /backend [status | native | opencode [url]]", false)
		m.followBottom()
		return nil
	}
}

func (m *Model) openBackendModelModal(chainEffort bool) tea.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	list, err := m.Backend.ListModels(ctx)
	cancel()
	if err != nil {
		m.Doc.AppendNotice("Could not list backend models: "+err.Error(), false)
		m.followBottom()
		return nil
	}
	if len(list) == 0 {
		m.Doc.AppendNotice("No models reported by "+m.Backend.Name()+" backend.", false)
		m.followBottom()
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].ProviderName != list[j].ProviderName {
			return strings.ToLower(list[i].ProviderName) < strings.ToLower(list[j].ProviderName)
		}
		return strings.ToLower(list[i].ModelName) < strings.ToLower(list[j].ModelName)
	})
	curProv, _, curModel, _, curEff := m.Backend.ModelDisplay()
	favRefs := stringSliceSetting(session.LoadSettings(), "favorite_models")
	favSet := map[string]bool{}
	for _, ref := range favRefs {
		favSet[ref] = true
	}
	makeOpt := func(mo backend.ModelOption, showProv bool) SelectOption {
		disp := mo.ModelName
		if disp == "" {
			disp = models.FriendlyModelName(mo.ModelID)
		}
		ref := mo.ProviderID + "/" + mo.ModelID
		label := disp
		if favSet[ref] || favSet[mo.ModelID] {
			label = "★ " + label
		}
		tag := ""
		if mo.ProviderID == curProv && mo.ModelID == curModel {
			tag = "active"
		}
		right := ""
		if mo.InputPrice > 0 || mo.OutputPrice > 0 {
			right = fmt.Sprintf("%s / %s", formatPriceVal(mo.InputPrice), formatPriceVal(mo.OutputPrice))
		} else if showProv && mo.ProviderName != "" {
			right = mo.ProviderName
		}
		return SelectOption{
			ID:         ref,
			Label:      label,
			Right:      right,
			Tag:        tag,
			Searchable: mo.ProviderID + " " + mo.ProviderName + " " + disp + " " + mo.ModelID,
			Value:      mo,
		}
	}

	var opts []SelectOption
	var favOpts []SelectOption
	byRef := map[string]backend.ModelOption{}
	for _, mo := range list {
		byRef[mo.ProviderID+"/"+mo.ModelID] = mo
	}
	for _, ref := range favRefs {
		if mo, ok := byRef[ref]; ok {
			favOpts = append(favOpts, makeOpt(mo, true))
		}
	}
	if len(favOpts) > 0 {
		opts = append(opts, SelectOption{Header: true, Label: "★ Favorites", Tag: m.Backend.Name()})
		opts = append(opts, favOpts...)
	}

	lastProv := ""
	for _, mo := range list {
		if mo.ProviderName != lastProv {
			opts = append(opts, SelectOption{Header: true, Label: mo.ProviderName, Tag: m.Backend.Name()})
			lastProv = mo.ProviderName
		}
		opts = append(opts, makeOpt(mo, false))
	}
	modal := NewSelectModal("model", "Select model ("+m.Backend.Name()+")", "Models served by "+m.Backend.Name(), opts, true, func(act ModalAction) {
		if !act.Confirmed {
			return
		}
		if act.Extra == "ctrl+s" {
			if act.Option != nil {
				if mo, ok := act.Option.Value.(backend.ModelOption); ok {
					added := toggleFavoriteModel(mo.ProviderID, mo.ModelID)
					if added {
						m.Doc.AppendNotice("Starred "+mo.ModelID+".", true)
					} else {
						m.Doc.AppendNotice("Unstarred "+mo.ModelID+".", true)
					}
					m.openBackendModelModal(chainEffort)
				}
			}
			return
		}
		if act.Option == nil {
			return
		}
		mo, ok := act.Option.Value.(backend.ModelOption)
		if !ok {
			return
		}
		eff := curEff
		if len(mo.Efforts) > 0 {
			found := false
			for _, e := range mo.Efforts {
				if e == eff {
					found = true
					break
				}
			}
			if !found {
				eff = mo.Efforts[0]
			}
		} else {
			eff = ""
		}
		b := m.Backend
		if err := b.SetModel(context.Background(), mo.ProviderID, mo.ModelID, eff); err != nil {
			m.Doc.AppendNotice("Model switch failed: "+err.Error(), false)
			m.followBottom()
			return
		}
		m.Doc.AppendNotice(fmt.Sprintf("Switched model to %s (%s).", mo.ModelID, mo.ProviderName), true)
		m.followBottom()
		if chainEffort && len(mo.Efforts) > 0 {
			disp := mo.ModelName
			if disp == "" {
				disp = models.FriendlyModelName(mo.ModelID)
			}
			m.openBackendEffortModalWithOptions(mo.ProviderID, mo.ProviderName, mo.ModelID, disp, mo.Efforts, eff)
		}
	})
	modal.ExtraKeys = map[string]string{
		"ctrl+s": "★ favorite",
	}
	modal.ExtraOrder = []string{"ctrl+s"}
	m.Modal = modal
	return nil
}

func (m *Model) openBackendEffortModal() tea.Cmd {
	pID, pName, mID, mName, curEff := m.Backend.ModelDisplay()
	if pID == "" || mID == "" {
		m.Doc.AppendNotice("No active model selected.", false)
		m.followBottom()
		return nil
	}
	var efforts []string
	foundModel := false
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	list, err := m.Backend.ListModels(ctx)
	cancel()
	if err == nil {
		for _, mo := range list {
			if mo.ProviderID == pID && mo.ModelID == mID {
				foundModel = true
				efforts = mo.Efforts
				if mName == "" && mo.ModelName != "" {
					mName = mo.ModelName
				}
				if pName == "" && mo.ProviderName != "" {
					pName = mo.ProviderName
				}
				break
			}
		}
	}
	if foundModel && len(efforts) == 0 {
		m.Doc.AppendNotice("Current model has no configurable effort levels.", true)
		m.followBottom()
		return nil
	}
	if !foundModel {
		efforts = []string{"low", "medium", "high", "xhigh", "max"}
	}
	return m.openBackendEffortModalWithOptions(pID, pName, mID, mName, efforts, curEff)
}

func (m *Model) openBackendEffortModalWithOptions(pID, pName, mID, mName string, efforts []string, curEff string) tea.Cmd {
	var opts []SelectOption
	for _, e := range efforts {
		tag := ""
		if e == curEff {
			tag = "active"
		}
		opts = append(opts, SelectOption{ID: e, Label: e, Tag: tag})
	}
	disp := mName
	if disp == "" {
		disp = mID
	}
	sub := "Model: " + disp
	if pName != "" {
		sub += " (" + pName + ")"
	}
	m.Modal = NewSelectModal("effort", "Reasoning effort", sub, opts, false, func(act ModalAction) {
		if act.Confirmed && act.Option != nil {
			if err := m.Backend.SetModel(context.Background(), pID, mID, act.Option.ID); err != nil {
				m.Doc.AppendNotice("Effort change failed: "+err.Error(), false)
			} else {
				m.Doc.AppendNotice("Reasoning effort set to "+act.Option.ID+".", true)
			}
			m.followBottom()
		}
	})
	return nil
}

func (m *Model) openBackendResumeModal() tea.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	sessions, err := m.Backend.ListSessions(ctx)
	cancel()
	if err != nil {
		m.Doc.AppendNotice("Could not list "+m.Backend.Name()+" sessions: "+err.Error(), false)
		m.followBottom()
		return nil
	}
	if len(sessions) == 0 {
		m.Doc.AppendNotice("No sessions available on "+m.Backend.Name()+" backend.", false)
		m.followBottom()
		return nil
	}
	curID := m.activeSessionID()
	var opts []SelectOption
	for _, s := range sessions {
		name := s.Title
		if name == "" {
			name = "(untitled)"
		}
		lbl := fmt.Sprintf("%-9s  %s", s.ShortID, truncateLabel(name, 52))
		tag := ""
		if s.ShortID == curID {
			tag = "current"
		}
		opts = append(opts, SelectOption{
			ID:         s.ShortID,
			Label:      lbl,
			Tag:        tag,
			Searchable: s.ShortID + " " + name + " " + s.RemoteID,
			Value:      s,
		})
	}
	m.Modal = NewSelectModal("resume", "Resume session ("+m.Backend.Name()+")", "Short IDs mapped to "+m.Backend.Name()+" sessions", opts, true, func(act ModalAction) {
		if !act.Confirmed || act.Option == nil {
			return
		}
		si, ok := act.Option.Value.(backend.SessionInfo)
		if !ok {
			return
		}
		if act.Extra == "ctrl+d" || act.Extra == "delete" {
			if si.ShortID == curID {
				m.Doc.AppendNotice("Cannot delete the active session.", false)
				return
			}
			if err := m.Backend.DeleteSession(context.Background(), si.RemoteID); err != nil {
				m.Doc.AppendNotice("Delete failed: "+err.Error(), false)
			} else {
				m.Doc.AppendNotice("Deleted session "+si.ShortID+".", true)
			}
			m.openBackendResumeModal()
			return
		}
		entries, title, swErr := m.Backend.SwitchSession(context.Background(), si.RemoteID)
		if swErr != nil {
			m.Doc.AppendNotice("Switch failed: "+swErr.Error(), false)
			return
		}
		m.Doc = NewLogDocument(m.Palette, m.Doc.Width)
		m.Doc.PanelWidth = m.Width
		m.appendWelcomeBanner()
		m.SessionTitle = title
		m.replayBackendTimeline(entries)
		m.Doc.AppendNotice("Resumed "+m.Backend.Name()+" session "+si.ShortID+".", true)
		m.followBottom()
	})
	return nil
}

func (m *Model) applyBackendRename(title string) tea.Cmd {
	if err := m.Backend.RenameSession(context.Background(), title); err != nil {
		m.Doc.AppendNotice("Could not rename session: "+err.Error(), false)
	} else {
		m.SessionTitle = title
		m.Doc.AppendNotice("Renamed session to "+title+".", true)
	}
	m.followBottom()
	return nil
}
