package backend

import (
	"context"
	"time"
)

// Capabilities declares which optional harness features a Backend supports.
// The TUI gates native-only commands (/undo, /context, plan mode) on these
// instead of assuming every backend can do what the native loop does.
type Capabilities struct {
	SupportsUndo        bool
	SupportsContextEdit bool
	SupportsPlanMode    bool
	SupportsPermissions bool
	SupportsModels      bool
	SupportsSteer       bool
	SupportsQueue       bool
	SupportsDiff        bool
}

// EventKind enumerates normalized UI events emitted by any Backend.
type EventKind string

const (
	EventTextDelta       EventKind = "text_delta"
	EventThinkingDelta   EventKind = "thinking_delta"
	EventToolStart       EventKind = "tool_start"
	EventToolEnd         EventKind = "tool_end"
	EventPermissionAsked EventKind = "permission_asked"
	EventUsage           EventKind = "usage"
	EventSessionRenamed  EventKind = "session_renamed"
	EventNotice          EventKind = "notice"
	EventTurnDone        EventKind = "turn_done"
)

// PermissionRequest represents a backend asking the user to approve a tool/action.
type PermissionRequest struct {
	ID        string
	SessionID string
	Action    string
	Message   string
	Resources []string
}

// Event is a normalized streaming or lifecycle update delivered to the TUI.
type Event struct {
	Kind            EventKind
	Text            string
	OK              bool
	ToolID          string
	ToolName        string
	Args            map[string]any
	Result          string
	ExitCode        int
	Permission      *PermissionRequest
	InputTokens     int
	OutputTokens    int
	CachedTokens    int
	ReasoningTokens int
	ContextWindow   int
	CostUSD         float64
	Title           string
	Status          string // "replied" | "done" | "interrupted" | "error"
	Summary         string
	Err             error
	Duration        time.Duration
}

// ImagePart is an image attached to a turn. Backends choose their own encoding.
type ImagePart struct {
	Name string
	MIME string
	Data []byte
}

// TurnRequest is a prompt submitted to a Backend.
type TurnRequest struct {
	Text     string
	Images   []ImagePart
	Delivery string // "" | "steer" | "queue"
}

// ModelOption describes a selectable model exposed by a Backend.
type ModelOption struct {
	Backend       string
	ProviderID    string
	ProviderName  string
	ModelID       string
	ModelName     string
	Efforts       []string
	ContextWindow int
	InputPrice    float64
	OutputPrice   float64
}

// SessionInfo summarizes a backend session mapped to a short Nowt ID.
type SessionInfo struct {
	ShortID   string
	RemoteID  string
	Backend   string
	Title     string
	Dir       string
	Turns     int
	UpdatedAt int64
}

// TimelineEntry is a normalized historical item used to replay a session into LogDocument.
type TimelineEntry struct {
	Kind     string // "user" | "assistant" | "tool"
	Text     string
	ToolName string
	Command  string
	Output   string
	ExitCode int
}

// Backend is the generalized harness contract implemented by external or pluggable
// agent backends (OpenCode v2, future ACP clients, etc.).
type Backend interface {
	Name() string
	Capabilities() Capabilities
	Start(ctx context.Context) error
	Submit(ctx context.Context, req TurnRequest) error
	Cancel(ctx context.Context) error
	Events() <-chan Event
	ListModels(ctx context.Context) ([]ModelOption, error)
	SetModel(ctx context.Context, providerID, modelID, effort string) error
	SetPlanMode(ctx context.Context, enabled bool) error
	ReplyPermission(ctx context.Context, requestID, decision string) error
	ListSessions(ctx context.Context) ([]SessionInfo, error)
	SwitchSession(ctx context.Context, remoteID string) ([]TimelineEntry, string, error)
	RenameSession(ctx context.Context, title string) error
	DeleteSession(ctx context.Context, remoteID string) error
	Diff(ctx context.Context) (string, error)
	SessionID() string
	ModelDisplay() (providerID, providerName, modelID, modelName, effort string)
	Close() error
}
