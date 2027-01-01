// SPDX-License-Identifier: GPL-3.0-or-later

// Package framework is the compiled-in feature framework. Features declare
// commands, access requirements, chat boundaries and lifecycle hooks; the
// framework owns Matrix access, authorization, target resolution, persistence,
// rate limits, retries and replies.
package framework

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	"github.com/plauderparty/butler/internal/framework/access"
	"github.com/plauderparty/butler/internal/framework/store"
	"github.com/plauderparty/butler/internal/framework/work"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/spaces"
)

type Role = access.Role

const (
	Member    = access.Member
	Moderator = access.Moderator
	Admin     = access.Admin
	Owner     = access.Owner
)

type Manifest struct {
	Key         string
	Name        string
	Description string
	// Role is the default minimum Matrix-derived role for the feature's
	// commands. Commands may override it with Access.
	Role access.Role
	// Chat controls whether this feature takes part in the optional AI chat.
	Chat bool
	// ChannelAccess controls whether the feature is available in channels by
	// default or only after an owner adds an explicit channel policy.
	ChannelAccess ChannelAccess
	// RequiresEnable makes the feature opt-in per target: outside Butler's
	// direct chat (and before delivering scheduled messages) the feature is
	// unavailable until an owner enables it for the governing Space or
	// standalone room. Missing settings mean disabled.
	RequiresEnable bool
}

// ChannelAccess determines the default channel-policy behavior. Channel
// policies only narrow Matrix permissions; they never grant authority.
type ChannelAccess string

const (
	ChannelInherit   ChannelAccess = ""
	ChannelAllowlist ChannelAccess = "allowlist"
)

type Feature interface {
	Manifest() Manifest
	Register(*Host) error
}

// AccessRule overrides a feature's default role for one command.
type AccessRule struct {
	Role access.Role
	// RoomLocal evaluates a room target against that room's own Matrix power
	// levels instead of authority inherited from a parent Space. Space targets
	// still use the Space's power levels.
	RoomLocal bool
}

type Target struct {
	Kind  spaces.Kind
	ID    id.RoomID
	Nodes []spaces.Node
}

// TargetQuery carries the trusted invocation context a feature may use to
// enumerate targets it owns. Arguments are already validated command values;
// they never grant authority.
type TargetQuery struct {
	Actor      id.UserID
	SourceRoom id.RoomID
	InDM       bool
	Arguments  Arguments
}

// TargetCandidate is one feature-owned resource that a command may act on.
// The framework still verifies that Butler is joined to it, that it is not a protected room, and that the actor has the required Matrix role.
type TargetCandidate struct {
	Kind spaces.Kind
	ID   id.RoomID
}

// TargetResolver restricts a command to resources owned by its feature instead
// of the generic current-room/conversation scope. It must only enumerate
// candidates; authorization and scope are still settled by the framework.
type TargetResolver func(context.Context, TargetQuery) ([]TargetCandidate, error)

// ModelParameterResolver returns the trusted, context-specific parameter
// definitions exposed to the assistant for one command. The model sees only
// these definitions (for example real configured destination choices), while
// typed CLI commands keep the static CommandSpec.Parameters.
type ModelParameterResolver func(context.Context, TargetQuery) ([]Parameter, error)

// CommandPreflight performs the read-only checks that must succeed before a
// state-changing command is offered for confirmation. It is called again
// before execution so a stale proposal can never bypass validation.
type CommandPreflight func(context.Context, *CommandContext) error

// CommandApplicability reports whether a command has a useful operation for
// the resolved target right now. It controls target choices and assistant
// discovery only. It must be read-only and never grants authority; execution
// and handlers still perform every authorization and precondition check.
type CommandApplicability func(context.Context, *CommandContext) bool

type Response struct {
	Text string
}

type CommandHandler func(context.Context, *CommandContext) (Response, error)

// ParameterType controls how a command parameter is parsed and described.
// Most parameters are single Matrix-safe tokens. A trailing text parameter
// carries bounded plain text and is never interpreted as markup, mentions or
// command syntax.
type ParameterType string

const (
	ParameterWord ParameterType = "word"
	ParameterUser ParameterType = "user"
	ParameterEnum ParameterType = "enum"
	// ParameterList consumes one or more tokens (comma- or whitespace-separated
	// in chat; supplied as a comma-separated string by the assistant). It must
	// be the last parameter of a command and is canonicalised as a
	// comma-separated list.
	ParameterList ParameterType = "list"
	// ParameterText consumes the remaining words as one bounded plain-text
	// value. It must be the last parameter.
	ParameterText ParameterType = "text"
)

// MaxListParameterItems bounds the number of entries one list parameter may
// carry so untrusted input cannot amplify work.
const MaxListParameterItems = 50

// MaxParameterValueRunes bounds one command argument token.
const MaxParameterValueRunes = 255

// MaxTextParameterRunes bounds trailing plain-text arguments.
const MaxTextParameterRunes = 500

// Model prompt bounds. Model-facing metadata is separate from the human CLI
// Summary fields so help text can stay expressive while the model receives
// only short, handcrafted instructions.
const (
	MaxModelActionNameLength           = 64
	MaxModelActionDescriptionLength    = 320
	MaxModelActionExamples             = 2
	MaxModelActionExampleLength        = 80
	MaxModelParameterDescriptionLength = 240

	// Reserved assistant tool names shared by the framework and assistant.
	ModelToolAskUser = "ask_user"
	ModelToolHelp    = "butler_help"

	// ModelPriorityCommon orders widely available actions before rarer
	// administrative ones so permission views share a longer prompt prefix.
	ModelPriorityCommon = -10
)

// ModelHint is handcrafted assistant-facing metadata for one chat-exposed
// command. Name maps back to the feature/command server-side and grants no
// authority of its own.
type ModelHint struct {
	Name        string
	Description string
	// Examples are short user utterances that should select this action.
	// They are appended to the model-facing tool description; prose is never
	// parsed as syntax.
	Examples []string
	// Priority orders actions in the model catalog. Lower values come first so
	// frequently available actions form the longest shared prompt prefix.
	Priority int
}

type Parameter struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	// ModelSummary optionally overrides Summary in the assistant tool schema.
	// Handcrafted model wording stays separate from human CLI help.
	ModelSummary string        `json:"model_summary,omitempty"`
	Type         ParameterType `json:"type"`
	Required     bool          `json:"required"`
	Values       []string      `json:"values,omitempty"`
	// Phrases permits ordinary spaces inside enum values. It is intended for
	// model-facing dynamic choices such as configured room names. Control
	// characters and line breaks remain forbidden, and values are still
	// validated against the exact enum list.
	Phrases bool `json:"phrases,omitempty"`
}

// ChatContextProvider returns bounded, trusted, live facts about a feature in
// one conversation. It is called only for chat-allowed features and must be
// read-only: no Matrix writes, no persistence and no mutation of discovery or
// model metadata. The framework sanitizes and bounds returned lines.
type ChatContextProvider func(context.Context, TargetQuery) []string

// Effect declares whether a command may be executed directly by the assistant.
type Effect string

const (
	EffectReadOnly    Effect = "read"
	EffectChange      Effect = "change"
	EffectDestructive Effect = "destructive"
)

type Arguments map[string]string

func (a Arguments) String(name string) string { return a[name] }

// ChatTrigger lets a feature declare an additional way a message can address
// the assistant. It only recognises text; sender eligibility, permissions and
// confirmations remain enforced by the framework.
type ChatTrigger struct {
	Name  string
	Match func(text string) (remaining string, matched bool)
}

// CommandGroupSpec describes an intermediate CLI path used only to organize
// and render commands. Groups never own commands or grant authority.
type CommandGroupSpec struct {
	Path    []string
	Summary string
	Order   int
}

type CommandSpec struct {
	// Group is the optional CLI path before Name. An empty Group keeps the
	// historical <feature-key> prefix. Multiple features may register
	// commands under the same Group; full command paths are globally unique.
	Group []string
	// Order controls sibling order in help. Equal orders sort by path.
	Order int
	Name  string
	// Aliases are optional exact first-token shorthands typed without the
	// !butler prefix, for example "top10" for "!top10". Aliases are globally
	// unique and may only target ContextOnly, non-administrative leaves.
	Aliases []string
	Summary string
	// Confirm is an optional trusted, user-facing confirmation phrase for
	// state changes. {target} is replaced with the selected Space/room name.
	// The framework adds "This will " before the phrase and the yes/no
	// instructions after it. When empty, a generic summary is used.
	Confirm string
	Targets []spaces.Kind // empty means both Space and room
	// DirectOnly limits a command to Butler's direct chat. Administrative and
	// configuration commands use it so group participants see the same member
	// capabilities regardless of their Matrix role. This is a surface rule in
	// addition to, never instead of, target authorization.
	DirectOnly bool
	// Applicable optional narrows target choices to operations that currently
	// have a useful effect for that target (for example, enabling only a
	// configured-but-disabled feature). It is evaluated read-only for chooser
	// and assistant discovery; explicit commands and execution still run their
	// own validation.
	Applicable CommandApplicability
	// ContextOnly binds the command to the room where it was invoked instead
	// of asking the actor to select a target. It is used for member commands
	// whose object is the caller's configured request context or active
	// resource, not an arbitrary room. No target prompt or model target hint is
	// involved; authorization is still checked against the source room.
	ContextOnly bool
	// ContextAvailable optionally narrows a ContextOnly command to origins
	// where it can actually run (for example a configured request channel).
	// It affects visibility and target discovery, never authority; handlers
	// still validate all state.
	ContextAvailable func(context.Context, TargetQuery) bool
	// ResolveTargets replaces the generic current-room/conversation target set
	// with resources owned by the feature. It is used for commands whose
	// object is a feature-managed room rather than an arbitrary Matrix room.
	ResolveTargets TargetResolver
	// Preflight validates that the selected target and arguments describe an
	// executable action before a confirmation is shown. The same checks run
	// again at execution time; handlers still enforce their own invariants.
	Preflight  CommandPreflight
	Parameters []Parameter
	// ModelParameters optionally narrows or replaces Parameters for the
	// assistant in a specific source conversation. It must return trusted
	// choices derived from the actor's Matrix context, never model input.
	ModelParameters ModelParameterResolver
	Effect          Effect
	// SkipConfirmation lets the assistant execute this additive state change
	// directly after authorization and preflight without a yes/no prompt. It is
	// only valid for EffectChange, never for destructive commands.
	SkipConfirmation bool
	// Default marks the feature's fallback command used when the first argument
	// is not a registered command name (or no command argument is given).
	Default bool
	// Access overrides Manifest.Role for this command.
	Access *AccessRule
	// HiddenFromChat removes the command from the filtered AI catalog even
	// when the feature has a chat policy.
	HiddenFromChat bool
	// Model is the handcrafted assistant-facing name and description. It is
	// required for every command exposed to chat.
	Model   *ModelHint
	Handler CommandHandler
}

// Path returns the registered CLI words after !butler, excluding parameters.
func (s CommandSpec) Path() []string {
	path := append([]string(nil), s.Group...)
	return append(path, s.Name)
}

// ID is the single canonical command identifier used by chat, pending flows
// and channel command allowlists.
func (s CommandSpec) ID() string { return strings.Join(s.Path(), "/") }

func (s CommandSpec) UsesLocalRoomAuthority() bool {
	return s.Access != nil && s.Access.RoomLocal
}

func (s CommandSpec) MinimumRole(m Manifest) access.Role {
	if s.Access != nil {
		return s.Access.Role
	}
	return m.Role
}

// ValidateArguments validates an untrusted named argument set against the
// command declaration and returns canonical values.
func (s CommandSpec) ValidateArguments(input map[string]string) (Arguments, error) {
	known := make(map[string]Parameter, len(s.Parameters))
	for _, p := range s.Parameters {
		known[p.Name] = p
	}
	for name := range input {
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("unknown parameter %q", name)
		}
	}
	out := make(Arguments)
	for _, p := range s.Parameters {
		raw, supplied := input[p.Name]
		if !supplied {
			if p.Required {
				return nil, fmt.Errorf("%s is required", p.Name)
			}
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, fmt.Errorf("%s must not be empty", p.Name)
		}
		if p.Type == ParameterList {
			items, err := parseListArgument(raw)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p.Name, err)
			}
			out[p.Name] = strings.Join(items, ",")
			continue
		}
		if p.Type == ParameterText {
			value := strings.Join(strings.Fields(raw), " ")
			if value == "" {
				return nil, fmt.Errorf("%s must not be empty", p.Name)
			}
			if len([]rune(value)) > MaxTextParameterRunes {
				return nil, fmt.Errorf("%s must contain at most %d characters", p.Name, MaxTextParameterRunes)
			}
			if strings.IndexFunc(value, unicode.IsControl) >= 0 {
				return nil, fmt.Errorf("%s must not contain control characters", p.Name)
			}
			out[p.Name] = value
			continue
		}
		if len([]rune(raw)) > MaxParameterValueRunes || strings.IndexFunc(raw, func(r rune) bool {
			return r == '\n' || r == '\r' || r == '\t' || r == '\x00' || r == 0x7f
		}) >= 0 || (!p.Phrases && strings.ContainsAny(raw, " \t\r\n")) {
			return nil, fmt.Errorf("%s must be one token without control characters", p.Name)
		}
		switch p.Type {
		case ParameterWord, ParameterUser:
			out[p.Name] = raw
		case ParameterEnum:
			found := ""
			for _, value := range p.Values {
				if strings.EqualFold(value, raw) {
					found = value
					break
				}
			}
			if found == "" {
				return nil, fmt.Errorf("%s must be one of: %s", p.Name, strings.Join(p.Values, ", "))
			}
			out[p.Name] = found
		default:
			return nil, fmt.Errorf("%s has unsupported type %q", p.Name, p.Type)
		}
	}
	return out, nil
}

func parseListArgument(raw string) ([]string, error) {
	if len([]rune(raw)) > 4096 || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return nil, errors.New("contains control characters or is too long")
	}
	items := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
	if len(items) == 0 {
		return nil, errors.New("must not be empty")
	}
	if len(items) > MaxListParameterItems {
		return nil, fmt.Errorf("must contain at most %d items", MaxListParameterItems)
	}
	for _, item := range items {
		if len([]rune(item)) > MaxParameterValueRunes {
			return nil, errors.New("item is too long")
		}
	}
	return items, nil
}

type CommandContext struct {
	Feature    string
	Actor      id.UserID
	Role       access.Role
	SourceRoom id.RoomID
	InDM       bool
	Target     Target
	Arguments  Arguments
}

func (h *Host) Command(spec CommandSpec) error {
	if err := validateCommandSpec(spec); err != nil {
		return fmt.Errorf("feature %s: %w", h.key, err)
	}
	if len(spec.Group) == 0 {
		// Ungrouped commands keep the feature key as their path prefix.
		spec.Group = []string{h.key}
	}
	for _, segment := range spec.Group {
		if !validIdentifier(segment) {
			return fmt.Errorf("feature %s: command %s has invalid group %q", h.key, spec.Name, segment)
		}
	}
	spec.Group = append([]string(nil), spec.Group...)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.commands == nil {
		h.commands = make(map[string]CommandSpec)
	}
	if _, exists := h.commands[spec.ID()]; exists {
		return fmt.Errorf("feature %s: duplicate command %s", h.key, spec.ID())
	}
	if spec.Default {
		parent := spec.Path()[:len(spec.Path())-1]
		for _, existing := range h.commands {
			if existing.Default && samePath(existing.Path()[:len(existing.Path())-1], parent) {
				return fmt.Errorf("feature %s: commands %s and %s cannot both be the default", h.key, existing.ID(), spec.ID())
			}
		}
	}
	h.commands[spec.ID()] = spec
	return nil
}

// CommandGroup declares presentation metadata for an intermediate path.
// Declarations are global metadata, not ownership: another feature may attach
// commands under the group without being able to change its authorization.
func (h *Host) CommandGroup(spec CommandGroupSpec) error {
	if len(spec.Path) == 0 || strings.TrimSpace(spec.Summary) == "" {
		return fmt.Errorf("feature %s: command group requires a path and summary", h.key)
	}
	for _, segment := range spec.Path {
		if !validIdentifier(segment) {
			return fmt.Errorf("feature %s: invalid command group segment %q", h.key, segment)
		}
	}
	spec.Path = append([]string(nil), spec.Path...)
	h.mu.Lock()
	h.groups = append(h.groups, spec)
	h.mu.Unlock()
	return nil
}

func samePath(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func validIdentifier(value string) bool {
	if value == "" || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validateCommandSpec(spec CommandSpec) error {
	if !validIdentifier(spec.Name) || spec.Handler == nil {
		return errors.New("command name (lowercase identifier) and handler are required")
	}
	if spec.Summary == "" {
		return errors.New("command summary is required")
	}
	if len([]rune(spec.Confirm)) > 240 || strings.IndexFunc(spec.Confirm, unicode.IsControl) >= 0 {
		return fmt.Errorf("command %s confirmation must be at most 240 printable characters", spec.Name)
	}
	switch spec.Effect {
	case EffectReadOnly, EffectChange, EffectDestructive:
	default:
		return fmt.Errorf("command %s has invalid effect %q", spec.Name, spec.Effect)
	}
	if spec.Effect == EffectDestructive && spec.Preflight == nil {
		return fmt.Errorf("destructive command %s requires a preflight", spec.Name)
	}
	if spec.ContextOnly && spec.ResolveTargets != nil {
		return fmt.Errorf("command %s cannot be both context-only and have a target resolver", spec.Name)
	}
	if spec.ContextAvailable != nil && !spec.ContextOnly {
		return fmt.Errorf("command %s context availability requires context-only", spec.Name)
	}
	for _, kind := range spec.Targets {
		if kind != spaces.KindSpace && kind != spaces.KindRoom {
			return fmt.Errorf("command %s has invalid target kind %q", spec.Name, kind)
		}
	}
	if spec.HiddenFromChat && spec.Model != nil {
		return fmt.Errorf("hidden command %s cannot declare a model hint", spec.Name)
	}
	if spec.Model != nil {
		if err := validateModelHint(spec.Model); err != nil {
			return fmt.Errorf("command %s model hint: %w", spec.Name, err)
		}
	}
	if spec.ModelParameters != nil && spec.Model == nil {
		return fmt.Errorf("command %s model parameter resolver requires a model hint", spec.Name)
	}
	if spec.SkipConfirmation && spec.Effect != EffectChange {
		return fmt.Errorf("command %s skip confirmation requires the change effect", spec.Name)
	}
	if err := ValidateParameters(spec.Parameters); err != nil {
		return fmt.Errorf("command %s: %w", spec.Name, err)
	}
	return nil
}

// ValidateParameters checks a command's static or dynamically resolved
// parameter definitions. Lists must be last and enum values are bounded tokens
// (or bounded phrases when Phrases is set on an enum).
func ValidateParameters(parameters []Parameter) error {
	seen := make(map[string]bool, len(parameters))
	for i, p := range parameters {
		if !validIdentifier(p.Name) || p.Summary == "" {
			return fmt.Errorf("parameter requires lowercase identifier name and summary")
		}
		if p.ModelSummary != "" {
			if err := validateModelText("parameter "+p.Name+" model summary", p.ModelSummary, MaxModelParameterDescriptionLength, false); err != nil {
				return err
			}
		}
		if seen[p.Name] {
			return fmt.Errorf("duplicate parameter %s", p.Name)
		}
		seen[p.Name] = true
		if p.Phrases && p.Type != ParameterEnum {
			return fmt.Errorf("parameter %s: phrases require enum type", p.Name)
		}
		switch p.Type {
		case ParameterWord, ParameterUser:
			if len(p.Values) > 0 {
				return fmt.Errorf("parameter %s: values require enum type", p.Name)
			}
		case ParameterList:
			if i != len(parameters)-1 {
				return fmt.Errorf("list parameter %s must be last", p.Name)
			}
			if len(p.Values) > 0 {
				return fmt.Errorf("parameter %s: values require enum type", p.Name)
			}
		case ParameterText:
			if i != len(parameters)-1 {
				return fmt.Errorf("text parameter %s must be last", p.Name)
			}
			if len(p.Values) > 0 {
				return fmt.Errorf("parameter %s: values require enum type", p.Name)
			}
		case ParameterEnum:
			if len(p.Values) == 0 {
				return fmt.Errorf("enum parameter %s requires values", p.Name)
			}
			values := make(map[string]bool, len(p.Values))
			for _, value := range p.Values {
				if value == "" || len([]rune(value)) > MaxParameterValueRunes || strings.IndexFunc(value, unicode.IsControl) >= 0 ||
					(!p.Phrases && strings.ContainsAny(value, " \t\r\n")) || values[strings.ToLower(value)] {
					return fmt.Errorf("enum parameter %s has invalid value %q", p.Name, value)
				}
				values[strings.ToLower(value)] = true
			}
		default:
			return fmt.Errorf("parameter %s has invalid type %q", p.Name, p.Type)
		}
	}
	return nil
}

// ValidateModelActionName applies the one model-action name contract shared by
// framework registration and the assistant's per-view catalog.
func ValidateModelActionName(name string) error {
	if name == "" {
		return errors.New("name is required")
	}
	if len(name) > MaxModelActionNameLength {
		return fmt.Errorf("name exceeds %d characters", MaxModelActionNameLength)
	}
	switch name {
	case ModelToolAskUser, ModelToolHelp:
		return fmt.Errorf("name %q is reserved", name)
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("name %q contains unsupported characters", name)
	}
	return nil
}

func validateModelHint(hint *ModelHint) error {
	if hint == nil {
		return errors.New("name is required")
	}
	if err := ValidateModelActionName(hint.Name); err != nil {
		return err
	}
	if err := validateModelText("description", hint.Description, MaxModelActionDescriptionLength, false); err != nil {
		return err
	}
	if len(hint.Examples) > MaxModelActionExamples {
		return fmt.Errorf("examples exceed %d entries", MaxModelActionExamples)
	}
	for _, example := range hint.Examples {
		if err := validateModelText("example", example, MaxModelActionExampleLength, false); err != nil {
			return err
		}
	}
	return nil
}

func validateModelText(label, value string, max int, optional bool) error {
	if value == "" {
		if optional {
			return nil
		}
		return fmt.Errorf("%s is required", label)
	}
	if len([]rune(value)) > max {
		return fmt.Errorf("%s exceeds %d characters", label, max)
	}
	if strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) }) >= 0 {
		return fmt.Errorf("%s contains control characters", label)
	}
	return nil
}

// Domain aliases keep feature packages independent from transport internals.
type Kind = spaces.Kind

const (
	KindSpace = spaces.KindSpace
	KindRoom  = spaces.KindRoom
)

type Node = spaces.Node
type Child = spaces.Child
type WalkItem = spaces.WalkItem
type JoinRuleState = spaces.JoinRuleState
type RoomInfo = matrix.RoomInfo
type JoinRules = matrix.JoinRules
type MemberState = matrix.MemberState
type CallMember = matrix.CallMember
type JoinRule = event.JoinRule

const (
	RoomTypeRoom  = pb.RoomTypeRoom
	RoomTypeSpace = pb.RoomTypeSpace
	RoomTypeCall  = pb.RoomTypeCall
	// CallRoomType is the MSC3417 creation content room type for MatrixRTC
	// voice/video rooms.
	CallRoomType = matrix.CallRoomType
	// RTCSlotEventType, RTCCallApplicationType and RTCCallSlotID describe the
	// standard open m.call slot required for MatrixRTC call presence.
	RTCSlotEventType         = matrix.RTCSlotEventType
	RTCSlotEventTypeUnstable = matrix.RTCSlotEventTypeUnstable
	RTCCallApplicationType   = matrix.RTCCallApplicationType
	RTCCallSlotID            = matrix.RTCCallSlotID
	RTCCallSlotIDCompat      = matrix.RTCCallSlotIDClient
	// TemporaryRoomMarkerType marks Butler-managed temporary rooms (currently
	// temporary voice rooms) so other features can inspect them explicitly.
	TemporaryRoomMarkerType    = "de.plauderparty.butler.voice_room"
	TemporaryRoomMarkerVersion = 1
	// Temporary-room marker visibility values.
	TemporaryRoomVisibilityPublic  = "public"
	TemporaryRoomVisibilityPrivate = "private"

	JoinRulePublic     = event.JoinRulePublic
	JoinRuleInvite     = event.JoinRuleInvite
	JoinRuleRestricted = event.JoinRuleRestricted
)

// TemporaryRoomMarker is the state-event payload Butler writes on managed
// temporary rooms. Keeping the wire shape here gives every feature that
// inspects marked rooms one authoritative definition.
type TemporaryRoomMarker struct {
	Version       int    `json:"version"`
	Owner         string `json:"owner"`
	SpaceID       string `json:"space_id"`
	DestinationID string `json:"destination_id"`
	Visibility    string `json:"visibility"`
}

func (m TemporaryRoomMarker) Valid() bool {
	return m.Version == TemporaryRoomMarkerVersion && m.Owner != "" && m.SpaceID != "" && m.DestinationID != "" &&
		(m.Visibility == TemporaryRoomVisibilityPublic || m.Visibility == TemporaryRoomVisibilityPrivate)
}

func (m TemporaryRoomMarker) Public() bool {
	return m.Valid() && m.Visibility == TemporaryRoomVisibilityPublic
}

func (m TemporaryRoomMarker) Content() map[string]any {
	raw, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

// ParseTemporaryRoomMarker decodes and validates a temporary-room marker. A
// missing or malformed marker returns false so callers can fail closed.
func ParseTemporaryRoomMarker(content map[string]any) (TemporaryRoomMarker, bool) {
	if content == nil {
		return TemporaryRoomMarker{}, false
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return TemporaryRoomMarker{}, false
	}
	var marker TemporaryRoomMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return TemporaryRoomMarker{}, false
	}
	if !marker.Valid() {
		return TemporaryRoomMarker{}, false
	}
	return marker, true
}

// RTCOpenCallSlotContent is the initial state content for an open unencrypted
// m.call MatrixRTC slot.
func RTCOpenCallSlotContent() map[string]any {
	return map[string]any{
		"status":      "open",
		"application": map[string]any{"type": RTCCallApplicationType},
	}
}

// RTCOpenCallSlotStateEvents returns open room-call slots in both the stable
// and pre-standard MatrixRTC event types and slot-ID spellings. Clients using
// any of the supported Element Call generations then find an existing slot
// without needing room state-send permission.
func RTCOpenCallSlotStateEvents() []RoomStateEvent {
	eventTypes := []string{RTCSlotEventType, RTCSlotEventTypeUnstable}
	slotIDs := []string{RTCCallSlotID, RTCCallSlotIDCompat}
	out := make([]RoomStateEvent, 0, len(eventTypes)*len(slotIDs))
	for _, eventType := range eventTypes {
		for _, slotID := range slotIDs {
			out = append(out, RoomStateEvent{
				Type:     eventType,
				StateKey: slotID,
				Content:  RTCOpenCallSlotContent(),
			})
		}
	}
	return out
}

// RateLimiter is the framework-owned bounded token bucket primitive exposed
// to features for operation-specific throttling.
type RateLimiter = work.RateLimiter

func NewRateLimiter(capacity, ratePerSecond float64, maxKeys int) *RateLimiter {
	return work.NewRateLimiter(capacity, ratePerSecond, maxKeys)
}

// Event aliases keep features independent from bus internals.
type Event = events.Event
type Subscription = events.Subscription

func RoomChangeKinds() []events.Kind   { return events.RoomChangeKinds() }
func PresentationKinds() []events.Kind { return events.PresentationKinds() }

// JoinSourceBotFollow identifies joins managed by the bot-follow feature.
const JoinSourceBotFollow = "feature:bot-follow"

// Channel policy chat override values shared by persistence, commands and
// feature management.
const (
	PolicyChatInherit = pb.PolicyChatInherit
	PolicyChatAllow   = pb.PolicyChatAllow
	PolicyChatDeny    = pb.PolicyChatDeny
)

// Store aliases used by feature packages.
type Setting = store.Setting
type Policy = store.Policy
type Document = store.Document
type Job = store.Job
type JobQueue = store.JobQueue

const (
	JobPending = pb.JobPending
	JobDone    = pb.JobDone
	JobSkipped = pb.JobSkipped
	JobFailed  = pb.JobFailed
)
