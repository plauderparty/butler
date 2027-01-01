// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/jsontime"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/events"
	framework "github.com/plauderparty/butler/internal/framework"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/services/forcedjoin"
	"github.com/plauderparty/butler/internal/spaces"
	"github.com/plauderparty/butler/internal/testsupport"
)

type testClock struct{ at time.Time }

func (c *testClock) Now() time.Time          { return c.at }
func (c *testClock) Advance(d time.Duration) { c.at = c.at.Add(d) }

type fixture struct {
	fx     *testsupport.Fixture
	hs     *testsupport.FakeHomeserver
	f      *Feature
	clock  *testClock
	owner  id.UserID
	alice  id.UserID
	bob    id.UserID
	carol  id.UserID
	remote id.UserID
	other  id.UserID
	root   id.RoomID
	sub1   id.RoomID
	sub2   id.RoomID
	global id.RoomID
	subReq id.RoomID
}

func newFixture(t *testing.T, maxInvites int, forced bool) *fixture {
	t.Helper()
	fx := testsupport.NewBot(t)
	hs := testsupport.NewFakeHomeserver(t)
	hs.ForceAvailable = forced
	testsupport.AttachFakeClient(t, fx.Bot, hs.Server.URL)
	log := zerolog.Nop()
	sp := spaces.New(fx.Bot, log)
	bus := events.New(log, 16)
	reg := framework.NewRegistry()
	f := New(maxInvites)
	if err := reg.Add(f); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterAll(fx.Bot, sp, forcedjoin.New(fx.Bot), bus, framework.NewStore(fx.App)); err != nil {
		t.Fatal(err)
	}
	fx.Bot.SetReadyForTest(true)
	clock := &testClock{at: time.Now().UTC().Add(time.Minute)}
	f.now = clock.Now
	for _, limiter := range []*framework.RateLimiter{
		f.createUserLimit, f.createSpaceLimit, f.createGlobalLimit,
		f.inviteGlobalLimit, f.inviteActorLimit, f.moveLimit, f.kickLimit, f.replyLimit,
	} {
		limiter.SetNow(clock.Now)
	}
	// Most tests should not accidentally trip burst limits; dedicated tests
	// replace the relevant limiter with a small one.
	f.createUserLimit = framework.NewRateLimiter(1000, 1000, 4096)
	f.createSpaceLimit = framework.NewRateLimiter(1000, 1000, 4096)
	f.createGlobalLimit = framework.NewRateLimiter(1000, 1000, 4096)
	f.inviteGlobalLimit = framework.NewRateLimiter(1000, 1000, 1)
	f.inviteActorLimit = framework.NewRateLimiter(1000, 1000, 4096)
	f.moveLimit = framework.NewRateLimiter(1000, 1000, 4096)
	f.kickLimit = framework.NewRateLimiter(1000, 1000, 4096)
	f.replyLimit = framework.NewRateLimiter(1000, 1000, 4096)
	for _, limiter := range []*framework.RateLimiter{
		f.createUserLimit, f.createSpaceLimit, f.createGlobalLimit,
		f.inviteGlobalLimit, f.inviteActorLimit, f.moveLimit, f.kickLimit, f.replyLimit,
	} {
		limiter.SetNow(clock.Now)
	}
	f.log = log

	ff := &fixture{
		fx: fx, hs: hs, f: f, clock: clock,
		owner: id.UserID("@owner:test"), alice: id.UserID("@alice:test"), bob: id.UserID("@bob:test"),
		carol: id.UserID("@carol:test"), remote: id.UserID("@remote:other"), other: id.UserID("@outsider:test"),
		root: id.RoomID("!space:test"), sub1: id.RoomID("!gaming:test"), sub2: id.RoomID("!music:test"),
		global: id.RoomID("!requests:test"), subReq: id.RoomID("!gaming-requests:test"),
	}
	botID := fx.Bot.UserID()
	rootUsers := map[id.UserID]int{ff.owner: 100, botID: 100, ff.alice: 0, ff.bob: 0, ff.remote: 0}
	testsupport.Room(t, fx.Bot, ff.root, "Space", "space", event.JoinRuleInvite, ff.owner, rootUsers)
	spaceUsers := map[id.UserID]int{ff.owner: 100, botID: 100}
	testsupport.Room(t, fx.Bot, ff.sub1, "Gaming", "space", event.JoinRuleInvite, ff.owner, spaceUsers)
	testsupport.Room(t, fx.Bot, ff.sub2, "Music", "space", event.JoinRuleInvite, ff.owner, spaceUsers)
	testsupport.Child(t, fx.Bot, ff.root, ff.sub1, true)
	testsupport.Child(t, fx.Bot, ff.root, ff.sub2, true)
	roomUsers := map[id.UserID]int{ff.owner: 100, botID: 100, ff.alice: 0, ff.bob: 0}
	testsupport.Room(t, fx.Bot, ff.global, "Request", "room", event.JoinRuleInvite, ff.owner, roomUsers)
	testsupport.Child(t, fx.Bot, ff.root, ff.global, true)
	subRoomUsers := map[id.UserID]int{ff.owner: 100, botID: 100, ff.alice: 0, ff.bob: 0}
	testsupport.Room(t, fx.Bot, ff.subReq, "Gaming Requests", "room", event.JoinRuleInvite, ff.owner, subRoomUsers)
	testsupport.Child(t, fx.Bot, ff.sub1, ff.subReq, true)

	for _, userID := range []id.UserID{ff.owner, ff.alice, ff.bob, ff.remote, botID} {
		hs.SetMemberState(ff.root, userID, event.MembershipJoin)
	}
	hs.SetMemberState(ff.root, ff.other, event.MembershipLeave)

	setDisplayName(t, fx.Bot, ff.global, ff.alice, "Alice")
	setDisplayName(t, fx.Bot, ff.global, ff.bob, "Bob")
	setDisplayName(t, fx.Bot, ff.subReq, ff.alice, "Alice")
	return ff
}

func setDisplayName(t *testing.T, bot *matrix.Bot, roomID id.RoomID, userID id.UserID, name string) {
	t.Helper()
	testsupport.StateFrom(t, bot, roomID, event.StateMember, string(userID), userID, map[string]any{
		"membership": "join", "displayname": name,
	})
}

func adminCtx(actor id.UserID, spaceID id.RoomID, args map[string]string) *framework.CommandContext {
	return &framework.CommandContext{
		Feature: Key, Actor: actor, Role: framework.Owner, SourceRoom: spaceID,
		Target:    framework.Target{Kind: framework.KindSpace, ID: spaceID},
		Arguments: framework.Arguments(args),
	}
}

func closeCtx(actor id.UserID, source, target id.RoomID) *framework.CommandContext {
	args := framework.Arguments{}
	if target != source {
		args["room"] = string(target)
	}
	return &framework.CommandContext{
		Feature: Key, Actor: actor, Role: framework.Member, SourceRoom: source,
		Target: framework.Target{Kind: framework.KindRoom, ID: source}, Arguments: args,
	}
}

func userCtx(actor id.UserID, roomID id.RoomID, args map[string]string) *framework.CommandContext {
	if args == nil {
		args = map[string]string{}
	}
	return &framework.CommandContext{
		Feature: Key, Actor: actor, Role: framework.Member, SourceRoom: roomID,
		Target:    framework.Target{Kind: framework.KindRoom, ID: roomID},
		Arguments: framework.Arguments(args),
	}
}

func createForTest(f *Feature, ctx context.Context, c *framework.CommandContext) (framework.Response, error) {
	if c.Arguments == nil {
		c.Arguments = framework.Arguments{}
	}
	if destination := c.Arguments.String("subspace"); destination != "" {
		c.Arguments["destination"] = destination
	}
	return f.cmdCreate(ctx, c)
}

func requireNoRoomAccess(t *testing.T, bot *matrix.Bot, roomID id.RoomID, userID id.UserID) {
	t.Helper()
	if state, known := bot.Member(roomID, userID); known && (state.Membership == event.MembershipJoin || state.Membership == event.MembershipInvite) {
		t.Fatalf("membership = %+v, want no access", state)
	}
}

func requireNoActiveRecord(t *testing.T, f *Feature, owner id.UserID) {
	t.Helper()
	if rec, ok, err := f.getRecord(context.Background(), owner); err != nil || ok {
		t.Fatalf("record = %+v ok=%v err=%v, want none", rec, ok, err)
	}
}

func (fx *fixture) configure(t *testing.T, prefix string) {
	t.Helper()
	ctx := context.Background()
	if _, err := fx.f.cmdDestinationAdd(ctx, adminCtx(fx.owner, fx.root, map[string]string{"subspace": "Gaming"})); err != nil {
		t.Fatalf("add Gaming: %v", err)
	}
	if _, err := fx.f.cmdDestinationAdd(ctx, adminCtx(fx.owner, fx.root, map[string]string{"subspace": "Music"})); err != nil {
		t.Fatalf("add Music: %v", err)
	}
	if _, err := fx.f.cmdRequestChannelSet(ctx, adminCtx(fx.owner, fx.root, map[string]string{"room": "Request"})); err != nil {
		t.Fatalf("set global request channel: %v", err)
	}
	if _, err := fx.f.cmdRequestChannelSet(ctx, adminCtx(fx.owner, fx.root, map[string]string{"room": "Gaming Requests", "subspace": "Gaming"})); err != nil {
		t.Fatalf("set Gaming request channel: %v", err)
	}
	if prefix != "" {
		if _, err := fx.f.cmdPrefixSet(ctx, adminCtx(fx.owner, fx.root, map[string]string{"prefix": prefix})); err != nil {
			t.Fatalf("set prefix: %v", err)
		}
	}
	if _, err := fx.f.cmdEnable(ctx, adminCtx(fx.owner, fx.root, nil)); err != nil {
		t.Fatalf("enable: %v", err)
	}
}

func (fx *fixture) create(t *testing.T, actor id.UserID, roomID id.RoomID, args map[string]string) (framework.Response, error) {
	t.Helper()
	return fx.f.cmdCreate(context.Background(), userCtx(actor, roomID, args))
}

func TestConfigureAndCreatePrivateRoom(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")

	// A global channel with multiple destinations requires a sub-Space choice.
	if _, err := fx.create(t, fx.alice, fx.global, map[string]string{"visibility": "private"}); err == nil {
		t.Fatal("expected missing destination selection to fail")
	}
	if len(fx.hs.CreatedRooms()) != 0 {
		t.Fatal("room was created despite invalid request")
	}

	resp, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": string(fx.bob) + "," + string(fx.remote),
	}))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	created := fx.hs.CreatedRooms()
	if len(created) != 1 {
		t.Fatalf("created rooms = %d, want 1", len(created))
	}
	roomID := created[0]
	if !strings.Contains(resp.Text, "voice-Alice") || !strings.Contains(resp.Text, "Gaming") {
		t.Fatalf("response = %q", resp.Text)
	}
	if strings.Contains(resp.Text, string(roomID)) {
		t.Fatalf("response exposed the room ID: %q", resp.Text)
	}
	info, ok := fx.fx.Bot.RoomInfo(roomID)
	if !ok {
		t.Fatal("created room not in cache")
	}
	if info.Name != "voice-Alice" {
		t.Fatalf("room name = %q, want voice-Alice", info.Name)
	}
	if info.Kind() != framework.RoomTypeCall {
		t.Fatalf("room kind = %q, want call", info.Kind())
	}
	for _, slotID := range []string{framework.RTCCallSlotID, framework.RTCCallSlotIDCompat} {
		if slot, ok := info.CallSlots[slotID]; !ok || slot.ApplicationType != framework.RTCCallApplicationType {
			t.Fatalf("created call room missing open MatrixRTC slot %q: %+v", slotID, info.CallSlots)
		}
	}
	if info.JoinRules.Rule != event.JoinRuleInvite {
		t.Fatalf("private join rule = %q, want invite", info.JoinRules.Rule)
	}
	if info.ActorPowerLevel(fx.alice) != 100 || info.ActorPowerLevel(fx.fx.Bot.UserID()) != 100 {
		t.Fatalf("owner/bot power levels = %d/%d, want 100/100", info.ActorPowerLevel(fx.alice), info.ActorPowerLevel(fx.fx.Bot.UserID()))
	}
	subInfo, _ := fx.fx.Bot.RoomInfo(fx.sub1)
	if _, ok := subInfo.SpaceChildren[roomID]; !ok {
		t.Fatal("created room is not linked as child of Gaming")
	}
	if _, ok := info.SpaceParents[fx.sub1]; !ok {
		t.Fatal("created room lacks reciprocal m.space.parent link")
	}
	rec, ok, err := fx.f.getRecord(context.Background(), fx.alice)
	if err != nil || !ok {
		t.Fatalf("record = %+v ok=%v err=%v", rec, ok, err)
	}
	if rec.RoomID != string(roomID) || rec.DestinationID != string(fx.sub1) || rec.Public {
		t.Fatalf("record = %+v", rec)
	}
	if len(rec.ManagedInvites) != 2 || rec.EmptySince == nil {
		t.Fatalf("record invites/timer = %+v", rec)
	}
	if state, known := fx.fx.Bot.Member(roomID, fx.alice); !known || state.Membership != event.MembershipInvite {
		t.Fatalf("creator membership = %+v known=%v, want invite when forced join is unavailable", state, known)
	}
	if !strings.Contains(resp.Text, "An invitation has been sent to you.") {
		t.Fatalf("response does not mention the creator invitation: %q", resp.Text)
	}

	// Only one active room per user globally.
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Music",
	})); err == nil || !strings.Contains(err.Error(), "already own") {
		t.Fatalf("duplicate create error = %v", err)
	}

	// Invitations are queued durably and processed by the watcher worker.
	fx.f.processInvites(context.Background())
	if got := fx.hs.Invites(roomID); got != 3 {
		t.Fatalf("invitations sent = %d, want 3 (creator, one local invitee, one remote invitee)", got)
	}

	// Public room: restricted join rule limited to the root Space.
	resp, err = createForTest(fx.f, context.Background(), userCtx(fx.bob, fx.global, map[string]string{
		"visibility": "public", "subspace": "Music",
	}))
	if err != nil {
		t.Fatalf("public create: %v", err)
	}
	publicID := fx.hs.CreatedRooms()[len(fx.hs.CreatedRooms())-1]
	publicInfo, _ := fx.fx.Bot.RoomInfo(publicID)
	if publicInfo.JoinRules.Rule != event.JoinRuleRestricted || len(publicInfo.JoinRules.Allows) != 1 || publicInfo.JoinRules.Allows[0] != fx.root {
		t.Fatalf("public join rules = %+v, want restricted to root Space", publicInfo.JoinRules)
	}
	if !strings.Contains(resp.Text, "public") {
		t.Fatalf("public response = %q", resp.Text)
	}
}

func TestCreateVisibilityDefaultsFromVisibilityAndInvitees(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	ctx := context.Background()

	// Without visibility or invitees, creation defaults to public.
	resp, err := createForTest(fx.f, ctx, userCtx(fx.alice, fx.global, map[string]string{
		"subspace": "Gaming",
	}))
	if err != nil {
		t.Fatalf("public default create: %v", err)
	}
	publicRoom := fx.hs.CreatedRooms()[len(fx.hs.CreatedRooms())-1]
	publicInfo, _ := fx.fx.Bot.RoomInfo(publicRoom)
	if publicInfo.JoinRules.Rule != event.JoinRuleRestricted || len(publicInfo.JoinRules.Allows) != 1 || publicInfo.JoinRules.Allows[0] != fx.root {
		t.Fatalf("default public join rules = %+v, want restricted to root Space", publicInfo.JoinRules)
	}
	if rec, ok, err := fx.f.getRecord(ctx, fx.alice); err != nil || !ok || !rec.Public {
		t.Fatalf("default public record = %+v ok=%v err=%v", rec, ok, err)
	}
	if !strings.Contains(resp.Text, "public") {
		t.Fatalf("default public response = %q", resp.Text)
	}

	// Naming invitees without visibility implies a private room.
	resp, err = createForTest(fx.f, ctx, userCtx(fx.bob, fx.global, map[string]string{
		"subspace": "Gaming", "users": string(fx.remote),
	}))
	if err != nil {
		t.Fatalf("invitee default create: %v", err)
	}
	privateRoom := fx.hs.CreatedRooms()[len(fx.hs.CreatedRooms())-1]
	privateInfo, _ := fx.fx.Bot.RoomInfo(privateRoom)
	if privateInfo.JoinRules.Rule != event.JoinRuleInvite {
		t.Fatalf("invitee default join rule = %q, want invite", privateInfo.JoinRules.Rule)
	}
	if rec, ok, err := fx.f.getRecord(ctx, fx.bob); err != nil || !ok || rec.Public {
		t.Fatalf("invitee default record = %+v ok=%v err=%v", rec, ok, err)
	}
	if !strings.Contains(resp.Text, "private") || !strings.Contains(resp.Text, "Queued invitation") {
		t.Fatalf("invitee default response = %q", resp.Text)
	}

	// An explicit public visibility wins even when invitees are named.
	resp, err = createForTest(fx.f, ctx, userCtx(fx.owner, fx.global, map[string]string{
		"visibility": "public", "subspace": "Gaming", "users": string(fx.remote),
	}))
	if err != nil {
		t.Fatalf("explicit public with invitees: %v", err)
	}
	explicitRoom := fx.hs.CreatedRooms()[len(fx.hs.CreatedRooms())-1]
	explicitInfo, _ := fx.fx.Bot.RoomInfo(explicitRoom)
	if explicitInfo.JoinRules.Rule != event.JoinRuleRestricted {
		t.Fatalf("explicit public join rule = %q, want restricted", explicitInfo.JoinRules.Rule)
	}
	if rec, ok, err := fx.f.getRecord(ctx, fx.owner); err != nil || !ok || !rec.Public {
		t.Fatalf("explicit public record = %+v ok=%v err=%v", rec, ok, err)
	}
	if !strings.Contains(resp.Text, "public") || !strings.Contains(resp.Text, "Queued invitation") {
		t.Fatalf("explicit public response = %q", resp.Text)
	}
}

func TestCreateModelRequiresAndGuidesVisibility(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	ctx := context.Background()

	params, err := fx.f.modelCreateParameters(ctx, framework.TargetQuery{Actor: fx.alice, SourceRoom: fx.global})
	if err != nil {
		t.Fatalf("model create parameters: %v", err)
	}
	var visibility *framework.Parameter
	for i := range params {
		if params[i].Name == "visibility" {
			visibility = &params[i]
		}
	}
	if visibility == nil || !visibility.Required || strings.Join(visibility.Values, "|") != "private|public" {
		t.Fatalf("visibility model parameter = %+v (all=%+v)", visibility, params)
	}
	var createSpec framework.CommandSpec
	for _, spec := range fx.f.commands() {
		if spec.Name == "create" {
			createSpec = spec
		}
	}
	if createSpec.Model == nil {
		t.Fatal("create command lacks model metadata")
	}
	description := createSpec.Model.Description
	for _, want := range []string{"temporary room", "without visibility, use private", "use ask_user", "public or private"} {
		if !strings.Contains(description, want) {
			t.Fatalf("model description missing %q: %s", want, description)
		}
	}
	if len([]rune(description)) > framework.MaxModelActionDescriptionLength {
		t.Fatalf("model description length = %d, want <= %d", len([]rune(description)), framework.MaxModelActionDescriptionLength)
	}
}

func TestPerSubspaceRequestChannelBindingAndMove(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "voice-")

	// The bound channel creates rooms in Gaming without naming a destination.
	if _, err := fx.create(t, fx.alice, fx.subReq, map[string]string{"visibility": "private"}); err != nil {
		t.Fatalf("create in bound channel: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	if rec, _, _ := fx.f.getRecord(context.Background(), fx.alice); rec.DestinationID != string(fx.sub1) {
		t.Fatalf("bound room destination = %q, want Gaming", rec.DestinationID)
	}
	// Requesting a different destination from a bound channel is rejected.
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.subReq, map[string]string{
		"visibility": "public", "subspace": "Music",
	})); err == nil || !strings.Contains(err.Error(), "bound to Space") {
		t.Fatalf("bound mismatch error = %v", err)
	}

	// Move the room from Gaming to Music.
	resp, err := fx.f.cmdMove(context.Background(), userCtx(fx.alice, fx.global, map[string]string{"subspace": "Music"}))
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if !strings.Contains(resp.Text, "Music") {
		t.Fatalf("move response = %q", resp.Text)
	}
	sub1Info, _ := fx.fx.Bot.RoomInfo(fx.sub1)
	sub2Info, _ := fx.fx.Bot.RoomInfo(fx.sub2)
	roomInfo, _ := fx.fx.Bot.RoomInfo(roomID)
	if _, ok := sub1Info.SpaceChildren[roomID]; ok {
		t.Fatal("old Space link still present after move")
	}
	if _, ok := sub2Info.SpaceChildren[roomID]; !ok {
		t.Fatal("new Space child link missing after move")
	}
	if _, ok := roomInfo.SpaceParents[fx.sub1]; ok {
		t.Fatal("old m.space.parent still present after move")
	}
	if _, ok := roomInfo.SpaceParents[fx.sub2]; !ok {
		t.Fatal("new m.space.parent missing after move")
	}
	if rec, _, _ := fx.f.getRecord(context.Background(), fx.alice); rec.DestinationID != string(fx.sub2) {
		t.Fatalf("record destination after move = %q", rec.DestinationID)
	}

	// A failed move leaves the existing placement intact.
	fx.hs.SetStatePutResponseFor(roomID, 403, "M_FORBIDDEN", "denied")
	if _, err := fx.f.cmdMove(context.Background(), userCtx(fx.alice, fx.global, map[string]string{"subspace": "Gaming"})); err == nil {
		t.Fatal("failed state write did not fail the move")
	}
	sub2Info, _ = fx.fx.Bot.RoomInfo(fx.sub2)
	roomInfo, _ = fx.fx.Bot.RoomInfo(roomID)
	if _, ok := sub2Info.SpaceChildren[roomID]; !ok {
		t.Fatal("failed move removed old child link")
	}
	if _, ok := roomInfo.SpaceParents[fx.sub2]; !ok {
		t.Fatal("failed move removed old m.space.parent link")
	}
	if rec, _, _ := fx.f.getRecord(context.Background(), fx.alice); rec.DestinationID != string(fx.sub2) {
		t.Fatalf("record destination after failed move = %q", rec.DestinationID)
	}
}

func TestExplicitInviteCapAndSpaceMembership(t *testing.T) {
	fx := newFixture(t, 2, false)
	fx.configure(t, "")

	// A non-Space member is rejected before a room is created.
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": "outsider",
	})); err == nil || !strings.Contains(err.Error(), "not a member") {
		t.Fatalf("outsider invitation error = %v", err)
	}
	if len(fx.hs.CreatedRooms()) != 0 {
		t.Fatal("room was created for invalid invitee")
	}
	// More than the configured cap is rejected before room creation.
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": string(fx.bob) + "," + string(fx.remote) + "," + string(fx.carol),
	})); err == nil || !strings.Contains(err.Error(), "at most 2") {
		t.Fatalf("too many users error = %v", err)
	}

	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": string(fx.bob) + "," + string(fx.remote),
	})); err != nil {
		t.Fatalf("create with two invitees: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	fx.f.processInvites(context.Background())
	if got := fx.hs.Invites(roomID); got != 3 {
		t.Fatalf("initial invites = %d, want 3 (creator plus two invitees)", got)
	}
	// Cumulative cap cannot be bypassed by another invite command.
	fx.hs.SetMemberState(fx.root, fx.carol, event.MembershipJoin)
	if _, err := fx.f.cmdInvite(context.Background(), userCtx(fx.alice, fx.global, map[string]string{"users": string(fx.carol)})); err == nil || !strings.Contains(err.Error(), "at most 2") {
		t.Fatalf("invite cap error = %v", err)
	}
	// Repeating the same command is idempotent and sends no extra invites.
	resp, err := fx.f.cmdInvite(context.Background(), userCtx(fx.alice, fx.global, map[string]string{"users": string(fx.bob)}))
	if err != nil {
		t.Fatalf("repeat invite: %v", err)
	}
	if !strings.Contains(resp.Text, "No new invitations") {
		t.Fatalf("repeat invite response = %q", resp.Text)
	}
	if got := fx.hs.Invites(roomID); got != 3 {
		t.Fatalf("invites after duplicate command = %d, want 3", got)
	}
}

func TestVoiceMineIsTypedOnlyAndInviteCopyStaysConcise(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	for _, spec := range fx.f.commands() {
		switch spec.Name {
		case "mine":
			if !spec.HiddenFromChat {
				t.Fatal("voice mine should stay typed-only so chat answers from verified context")
			}
		case "invite":
			if spec.Confirm != "invite {users} to {target}" {
				t.Fatalf("invite confirmation = %q", spec.Confirm)
			}
		}
	}
	ctx := context.Background()
	if _, err := createForTest(fx.f, ctx, userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err != nil {
		t.Fatalf("create: %v", err)
	}
	resp, err := fx.f.cmdMine(ctx, userCtx(fx.alice, fx.global, nil))
	if err != nil {
		t.Fatalf("mine: %v", err)
	}
	if want := "voice-Alice (private, active, in Gaming, invites 0/12)."; resp.Text != want {
		t.Fatalf("mine response = %q, want %q", resp.Text, want)
	}
	resp, err = fx.f.cmdInvite(ctx, userCtx(fx.alice, fx.global, map[string]string{"users": string(fx.bob)}))
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	if want := "Queued invitation for bob to voice-Alice (1/12)."; resp.Text != want {
		t.Fatalf("invite response = %q, want %q", resp.Text, want)
	}
}

func TestInviteLimitZeroDisablesBotInvitations(t *testing.T) {
	fx := newFixture(t, 0, false)
	fx.configure(t, "")
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": string(fx.bob),
	})); err == nil || !strings.Contains(err.Error(), "at most 0") {
		t.Fatalf("zero invite cap error = %v", err)
	}
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err != nil {
		t.Fatalf("create without invitees with cap 0: %v", err)
	}
}

func TestForcedJoinLocalOnlyAndRemoteInvite(t *testing.T) {
	fx := newFixture(t, 12, true)
	fx.configure(t, "")
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": string(fx.bob) + "," + string(fx.remote),
	})); err != nil {
		t.Fatalf("create: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	fx.f.processInvites(context.Background())
	calls := fx.hs.AdminJoinCalls()
	if len(calls) != 2 || calls[0].RoomID != roomID || calls[0].UserID != fx.alice || calls[1].RoomID != roomID || calls[1].UserID != fx.bob {
		t.Fatalf("admin join calls = %+v, want creator alice and local invitee bob", calls)
	}
	if state, known := fx.fx.Bot.Member(roomID, fx.alice); !known || state.Membership != event.MembershipJoin {
		t.Fatalf("creator membership = %+v known=%v, want immediate join", state, known)
	}
	if got := fx.hs.Invites(roomID); got != 1 {
		t.Fatalf("invites = %d, want only remote user", got)
	}
	if state, known := fx.fx.Bot.Member(roomID, fx.remote); !known || state.Membership != event.MembershipInvite {
		t.Fatalf("remote membership = %+v known=%v, want invite", state, known)
	}
}

func TestCreateJoinsLocalOwnerBeforeReportingSuccess(t *testing.T) {
	fx := newFixture(t, 12, true)
	fx.configure(t, "")
	resp, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	}))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	if state, known := fx.fx.Bot.Member(roomID, fx.alice); !known || state.Membership != event.MembershipJoin {
		t.Fatalf("creator membership = %+v known=%v, want join", state, known)
	}
	calls := fx.hs.AdminJoinCalls()
	if len(calls) != 1 || calls[0].RoomID != roomID || calls[0].UserID != fx.alice {
		t.Fatalf("admin join calls = %+v, want the creator joined immediately", calls)
	}
	if !strings.Contains(resp.Text, "Created the private temporary voice room") || strings.Contains(resp.Text, "invitation has been sent") {
		t.Fatalf("response = %q, want direct creation without an invitation notice", resp.Text)
	}
	if rec, ok, err := fx.f.getRecord(context.Background(), fx.alice); err != nil || !ok || rec.RoomID != string(roomID) {
		t.Fatalf("record = %+v ok=%v err=%v", rec, ok, err)
	}
}

func TestCreateFallsBackToInviteWhenForcedJoinIsUnavailable(t *testing.T) {
	fx := newFixture(t, 12, true)
	fx.configure(t, "")
	fx.hs.SetAdminProbeStatus(403)
	resp, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	}))
	if err != nil {
		t.Fatalf("create with invite fallback: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	if state, known := fx.fx.Bot.Member(roomID, fx.alice); !known || state.Membership != event.MembershipInvite {
		t.Fatalf("creator membership = %+v known=%v, want invite", state, known)
	}
	if !strings.Contains(resp.Text, "An invitation has been sent to you.") {
		t.Fatalf("response = %q, want invitation notice", resp.Text)
	}
}

func TestCreateRollsBackWhenOwnerJoinFails(t *testing.T) {
	fx := newFixture(t, 12, true)
	fx.configure(t, "")
	fx.hs.SetAdminJoinResponseFor("", 500, "M_UNKNOWN", "join failed")
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err == nil || !strings.Contains(err.Error(), "grant temporary voice room access") {
		t.Fatalf("create error = %v, want owner access failure", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	requireNoActiveRecord(t, fx.f, fx.alice)
	if got := fx.hs.Leaves(roomID); got != 1 {
		t.Fatalf("leaves = %d, want 1", got)
	}
	requireNoRoomAccess(t, fx.fx.Bot, roomID, fx.alice)
}

func TestCreateRollsBackWhenOwnerInviteFails(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	fx.hs.SetInviteResponseFor("", 500, "M_UNKNOWN", "invite failed")
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err == nil || !strings.Contains(err.Error(), "grant temporary voice room access") {
		t.Fatalf("create error = %v, want owner access failure", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	requireNoActiveRecord(t, fx.f, fx.alice)
	if got := fx.hs.Invites(roomID); got != 0 {
		t.Fatalf("successful invites = %d, want 0", got)
	}
	if got := fx.hs.Leaves(roomID); got != 1 {
		t.Fatalf("leaves = %d, want 1", got)
	}
	requireNoRoomAccess(t, fx.fx.Bot, roomID, fx.alice)
}

func TestCreateRollsBackOwnerAccessWhenSpaceLinkFails(t *testing.T) {
	fx := newFixture(t, 12, true)
	fx.configure(t, "")
	fx.hs.SetStatePutResponseFor("", 500, "M_UNKNOWN", "state write failed")
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err == nil || !strings.Contains(err.Error(), "link temporary voice room into Space") {
		t.Fatalf("create error = %v, want Space link failure", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	requireNoRoomAccess(t, fx.fx.Bot, roomID, fx.alice)
	if kicks := fx.hs.Kicks(roomID); len(kicks) != 1 || kicks[0] != fx.alice {
		t.Fatalf("kicks = %+v, want creator removed before Butler leaves", kicks)
	}
	if got := fx.hs.Leaves(roomID); got != 1 {
		t.Fatalf("leaves = %d, want 1", got)
	}
	requireNoActiveRecord(t, fx.f, fx.alice)
}

func TestEmptyCallExpiryAndActiveCallKeepAlive(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": string(fx.bob),
	})); err != nil {
		t.Fatalf("create: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	fx.f.processInvites(context.Background())
	testsupport.Member(t, fx.fx.Bot, roomID, fx.alice, "join")
	now := fx.clock.Now()
	fx.fx.Bot.UpdateRoomMeta(roomID, func(info *matrix.RoomInfo) {
		info.CallSlots = map[string]matrix.CallSlot{"m.call#voice": {ApplicationType: "m.call"}}
		info.CallMembers = map[string]matrix.CallMember{"alice": {
			UserID: fx.alice, Active: true, ExpiresAt: now.Add(time.Hour),
			SlotID: "m.call#voice", ApplicationType: "m.call",
		}}
	})
	fx.clock.Advance(2 * time.Minute)
	fx.f.reconcile(context.Background())
	if rec, ok, _ := fx.f.getRecord(context.Background(), fx.alice); !ok || rec.EmptySince != nil {
		t.Fatalf("active call should keep room alive and clear EmptySince: ok=%v rec=%+v", ok, rec)
	}
	// Call ends.
	fx.fx.Bot.UpdateRoomMeta(roomID, func(info *matrix.RoomInfo) {
		info.CallMembers = map[string]matrix.CallMember{}
	})
	fx.f.reconcile(context.Background())
	rec, ok, _ := fx.f.getRecord(context.Background(), fx.alice)
	if !ok || rec.EmptySince == nil {
		t.Fatalf("empty call did not start grace timer: ok=%v rec=%+v", ok, rec)
	}
	fx.clock.Advance(30 * time.Second)
	fx.f.reconcile(context.Background())
	if _, ok, _ := fx.f.getRecord(context.Background(), fx.alice); !ok {
		t.Fatal("room expired before the one minute grace period")
	}
	fx.clock.Advance(31 * time.Second)
	fx.f.reconcile(context.Background())
	if _, ok, _ := fx.f.getRecord(context.Background(), fx.alice); ok {
		t.Fatal("expired room record still present")
	}
	if fx.hs.Leaves(roomID) != 1 {
		t.Fatalf("room leaves = %d, want 1", fx.hs.Leaves(roomID))
	}
	kicks := fx.hs.Kicks(roomID)
	if len(kicks) != 2 {
		t.Fatalf("kicked users = %v, want bob and alice", kicks)
	}
	subInfo, _ := fx.fx.Bot.RoomInfo(fx.sub1)
	if _, ok := subInfo.SpaceChildren[roomID]; ok {
		t.Fatal("expired room link still present")
	}
	if state, known := fx.fx.Bot.RoomInfo(roomID); known && state.JoinRules.Rule != event.JoinRuleInvite {
		t.Fatalf("expired room join rule = %q, want invite-only", state.JoinRules.Rule)
	}
}

func TestManualClosePermissionsAndOwnerOverride(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err != nil {
		t.Fatalf("create: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	if _, err := fx.f.cmdClose(context.Background(), closeCtx(fx.bob, fx.global, roomID)); err == nil {
		t.Fatal("non-owner closed another user's room")
	}
	if _, err := fx.f.cmdClose(context.Background(), closeCtx(fx.alice, fx.global, roomID)); err != nil {
		t.Fatalf("creator close: %v", err)
	}
	if _, ok, _ := fx.f.getRecord(context.Background(), fx.alice); ok {
		t.Fatal("record still present after manual close")
	}
	if fx.hs.Leaves(roomID) != 1 {
		t.Fatalf("leaves after manual close = %d, want 1", fx.hs.Leaves(roomID))
	}

	// A Space owner may close another user's managed room with an explicit ID.
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.bob, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err != nil {
		t.Fatalf("bob create: %v", err)
	}
	bobRoom := fx.hs.CreatedRooms()[len(fx.hs.CreatedRooms())-1]
	if _, err := fx.f.cmdClose(context.Background(), closeCtx(fx.owner, fx.global, bobRoom)); err != nil {
		t.Fatalf("Space owner close: %v", err)
	}
	if _, ok, _ := fx.f.getRecord(context.Background(), fx.bob); ok {
		t.Fatal("bob record still present after owner close")
	}
}

func TestInvitationRateLimitDefersBurst(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	fx.f.inviteGlobalLimit = framework.NewRateLimiter(1, 0.0001, 1)
	fx.f.inviteGlobalLimit.SetNow(fx.clock.Now)
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming", "users": string(fx.bob) + "," + string(fx.remote),
	})); err != nil {
		t.Fatalf("create: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	fx.f.processInvites(context.Background())
	if got := fx.hs.Invites(roomID); got != 2 {
		t.Fatalf("invites in one burst = %d, want 2 (immediate creator invite plus one queued invite)", got)
	}
	jobs, err := fx.f.inviteJobs().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	deferred := 0
	for _, job := range jobs {
		if job.Status == framework.JobPending && job.NextAttemptAt.After(fx.clock.Now()) {
			deferred++
		}
	}
	if deferred != 1 {
		t.Fatalf("deferred invite jobs = %d, want 1 (jobs=%+v)", deferred, jobs)
	}
}

func TestReplyRateLimitDropsMessages(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	fx.f.replyLimit = framework.NewRateLimiter(1, 0.0001, 10)
	fx.f.replyLimit.SetNow(fx.clock.Now)
	resp, err := fx.f.cmdMine(context.Background(), userCtx(fx.alice, fx.global, nil))
	if err != nil || resp.Text == "" {
		t.Fatalf("first reply = %q err=%v", resp.Text, err)
	}
	resp, err = fx.f.cmdMine(context.Background(), userCtx(fx.alice, fx.global, nil))
	if err != nil || resp.Text != "" {
		t.Fatalf("rate-limited reply = %q err=%v, want empty", resp.Text, err)
	}
}

func TestOrphanMarkerRoomIsAdoptedAndExpired(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	roomID, err := fx.f.host.Actions().CreateRoom(context.Background(), framework.RoomCreateRequest{
		Name: "voice-orphan", RoomType: framework.CallRoomType, JoinRule: framework.JoinRuleInvite,
		Owner: fx.alice, InitialState: []framework.RoomStateEvent{{
			Type: framework.TemporaryRoomMarkerType, StateKey: "", Content: map[string]any{
				"version": framework.TemporaryRoomMarkerVersion, "owner": string(fx.alice), "space_id": string(fx.root),
				"destination_id": string(fx.sub1), "visibility": "private",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.f.host.Actions().AddSpaceChild(context.Background(), fx.sub1, roomID); err != nil {
		t.Fatal(err)
	}
	fx.f.reconcile(context.Background())
	rec, ok, err := fx.f.getRecord(context.Background(), fx.alice)
	if err != nil || !ok || rec.RoomID != string(roomID) {
		t.Fatalf("orphan not adopted: rec=%+v ok=%v err=%v", rec, ok, err)
	}
	fx.clock.Advance(2 * time.Minute)
	fx.f.reconcile(context.Background())
	if _, ok, _ := fx.f.getRecord(context.Background(), fx.alice); ok {
		t.Fatal("adopted orphan did not expire")
	}
	if fx.hs.Leaves(roomID) != 1 {
		t.Fatalf("orphan leaves = %d, want 1", fx.hs.Leaves(roomID))
	}
}

func TestServerlessRoomIDsConfigureRequestChannel(t *testing.T) {
	fx := newFixture(t, 12, false)
	spaceID := id.RoomID("!serverless-voice-space")
	roomID := id.RoomID("!serverless-request-room")
	botID := fx.fx.Bot.UserID()
	testsupport.Room(t, fx.fx.Bot, spaceID, "Voice Space", "space", event.JoinRuleInvite, fx.owner,
		map[id.UserID]int{fx.owner: 100, botID: 100})
	testsupport.Room(t, fx.fx.Bot, roomID, "Request Room", "room", event.JoinRuleInvite, fx.owner,
		map[id.UserID]int{fx.owner: 100, botID: 100})
	testsupport.Child(t, fx.fx.Bot, spaceID, roomID, true)

	ctx := context.Background()
	resp, err := fx.f.cmdRequestChannelSet(ctx, adminCtx(fx.owner, spaceID, map[string]string{"room": string(roomID)}))
	if err != nil {
		t.Fatalf("configure serverless request channel: %v", err)
	}
	if !strings.Contains(resp.Text, "Request Room") || !strings.Contains(resp.Text, "Voice Space") {
		t.Fatalf("response = %q", resp.Text)
	}
	setting, ok, err := fx.f.loadSpaceConfig(ctx, spaceID)
	if err != nil || !ok {
		t.Fatalf("load serverless Space config: ok=%v err=%v", ok, err)
	}
	channel, ok := setting.Config.channelForRoom(string(roomID))
	if !ok || channel.RoomID != string(roomID) {
		t.Fatalf("serverless request channel not persisted: %+v", setting.Config.RequestChannels)
	}
}

func TestConfigPermissionsAndChannelClaim(t *testing.T) {
	fx := newFixture(t, 12, false)
	if _, err := fx.f.cmdDestinationAdd(context.Background(), adminCtx(fx.alice, fx.root, map[string]string{"subspace": "Gaming"})); err == nil {
		t.Fatal("non-owner configured destination")
	}
	if _, err := fx.f.cmdEnable(context.Background(), adminCtx(fx.owner, fx.root, nil)); err == nil {
		t.Fatal("enabled without destination")
	}
	if _, err := fx.f.cmdDestinationAdd(context.Background(), adminCtx(fx.owner, fx.root, map[string]string{"subspace": "Gaming"})); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.f.cmdDestinationAdd(context.Background(), adminCtx(fx.owner, fx.root, map[string]string{"subspace": "Music"})); err != nil {
		t.Fatal(err)
	}
	// A second Space cannot claim the same request channel.
	root2 := id.RoomID("!space2:test")
	botID := fx.fx.Bot.UserID()
	testsupport.Room(t, fx.fx.Bot, root2, "Other Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100, botID: 100})
	testsupport.Child(t, fx.fx.Bot, root2, fx.global, false)
	if _, err := fx.f.cmdRequestChannelSet(context.Background(), adminCtx(fx.owner, root2, map[string]string{"room": string(fx.global)})); err == nil {
		t.Fatal("cross-Space channel claim with unverified private link was accepted")
	}
	if _, err := fx.f.cmdRequestChannelSet(context.Background(), adminCtx(fx.owner, fx.root, map[string]string{"room": "Request"})); err != nil {
		t.Fatal(err)
	}
	// Same channel in another Space with a shared room link is rejected by the claim check.
	testsupport.Child(t, fx.fx.Bot, root2, fx.global, true)
	if _, err := fx.f.cmdRequestChannelSet(context.Background(), adminCtx(fx.owner, root2, map[string]string{"room": string(fx.global)})); err == nil || !strings.Contains(err.Error(), "already configured") {
		t.Fatalf("duplicate channel claim error = %v", err)
	}
}

func TestConcurrentSetupCannotClaimSameRequestChannel(t *testing.T) {
	fx := newFixture(t, 12, false)
	root2 := id.RoomID("!space2:test")
	botID := fx.fx.Bot.UserID()
	testsupport.Room(t, fx.fx.Bot, root2, "Other Space", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100, botID: 100})
	testsupport.Child(t, fx.fx.Bot, root2, fx.global, true)

	ctx := context.Background()
	// Hold the configuration lock so both callers enter setup before either can
	// save. The second serialized caller must observe the first claim.
	fx.f.configMu.Lock()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, spaceID := range []id.RoomID{fx.root, root2} {
		go func(spaceID id.RoomID) {
			<-start
			_, err := fx.f.cmdSetup(ctx, adminCtx(fx.owner, spaceID, map[string]string{"room": "Request"}))
			results <- err
		}(spaceID)
	}
	close(start)
	time.Sleep(50 * time.Millisecond)
	fx.f.configMu.Unlock()

	successes := 0
	for range 2 {
		if err := <-results; err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent setup successes = %d, want 1", successes)
	}
	spaces, err := fx.f.allSpaceSettings()
	if err != nil {
		t.Fatal(err)
	}
	claims := 0
	for _, setting := range spaces {
		if _, ok := setting.Config.channelForRoom(string(fx.global)); ok {
			claims++
		}
	}
	if claims != 1 {
		t.Fatalf("channel claims = %d, want 1", claims)
	}
}

func TestChooseSubspaceByNameAmbiguousFailsClosed(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	// Add another Space with the same display name inside the root to create ambiguity.
	dup := id.RoomID("!gaming2:test")
	botID := fx.fx.Bot.UserID()
	testsupport.Room(t, fx.fx.Bot, dup, "Gaming", "space", event.JoinRuleInvite, fx.owner, map[id.UserID]int{fx.owner: 100, botID: 100})
	testsupport.Child(t, fx.fx.Bot, fx.root, dup, true)
	if _, err := fx.f.cmdDestinationAdd(context.Background(), adminCtx(fx.owner, fx.root, map[string]string{"subspace": string(dup)})); err != nil {
		t.Fatal(err)
	}
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{"visibility": "private", "subspace": "Gaming"})); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous Space error = %v", err)
	}
	// Selecting by room ID remains unambiguous.
	if _, err := createForTest(fx.f, context.Background(), userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": string(fx.sub1),
	})); err != nil {
		t.Fatalf("create by Space ID: %v", err)
	}
}

func TestAtomicRecordUpdatesPreserveIndependentFields(t *testing.T) {
	fx := newFixture(t, 12, false)
	ctx := context.Background()
	rec := RoomRecord{
		RoomID: "!room:test", Owner: string(fx.alice),
		SpaceID: string(fx.root), DestinationID: string(fx.sub1),
	}
	if err := fx.f.putRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.f.updateRecord(ctx, fx.alice, func(current *RoomRecord) (bool, error) {
		current.DestinationID = string(fx.sub2)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.f.updateRecord(ctx, fx.alice, func(current *RoomRecord) (bool, error) {
		current.Closing = true
		current.CloseReason = "test"
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := fx.f.getRecord(ctx, fx.alice)
	if err != nil || !ok {
		t.Fatalf("record missing: ok=%v err=%v", ok, err)
	}
	if got.DestinationID != string(fx.sub2) || !got.Closing || got.CloseReason != "test" {
		t.Fatalf("atomic updates lost fields: %+v", got)
	}
	if err := fx.f.deleteRecordIfRoom(ctx, fx.alice, fx.root); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := fx.f.getRecord(ctx, fx.alice); !ok {
		t.Fatal("mismatched conditional delete removed record")
	}
	if err := fx.f.deleteRecordIfRoom(ctx, fx.alice, id.RoomID(rec.RoomID)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := fx.f.getRecord(ctx, fx.alice); ok {
		t.Fatal("matching conditional delete kept record")
	}
}

func TestMarkerRoundTrip(t *testing.T) {
	rec, ok := parseMarker("!room:test", map[string]any{
		"version": float64(1), "owner": "@a:test", "space_id": "!s:test",
		"destination_id": "!d:test", "visibility": "public",
	})
	if !ok || rec.Owner != "@a:test" || !rec.Public || rec.SpaceID != "!s:test" {
		t.Fatalf("marker parse = %+v ok=%v", rec, ok)
	}
	if _, ok := parseMarker("!room:test", map[string]any{"version": 2}); ok {
		t.Fatal("unsupported marker version accepted")
	}
}

func TestSetupAllowsConfiguredSpaceItselfAsDestination(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.hs.SetMemberState(fx.sub1, fx.alice, event.MembershipJoin)
	fx.hs.SetMemberState(fx.sub1, fx.bob, event.MembershipJoin)
	ctx := context.Background()
	setupCtx := &framework.CommandContext{
		Feature: Key, Actor: fx.owner, Role: framework.Owner,
		SourceRoom: fx.subReq,
		Target:     framework.Target{Kind: framework.KindSpace, ID: fx.sub1},
		Arguments:  framework.Arguments{"subspace": "Gaming"},
	}
	if _, err := fx.f.cmdSetup(ctx, setupCtx); err != nil {
		t.Fatalf("setup with request channel inside destination Space: %v", err)
	}
	setting, ok, err := fx.f.loadSpaceConfig(ctx, fx.sub1)
	if err != nil || !ok || !setting.Enabled || len(setting.Config.Destinations) != 1 || setting.Config.Destinations[0] != string(fx.sub1) {
		t.Fatalf("saved destination config = %+v ok=%v err=%v", setting, ok, err)
	}
	channel, ok := setting.Config.channelForRoom(string(fx.subReq))
	if !ok || channel.SubspaceID != "" {
		t.Fatalf("saved request channel = %+v ok=%v", channel, ok)
	}
	// The single configured destination is resolved automatically by the model view.
	params, err := fx.f.modelCreateParameters(ctx, framework.TargetQuery{Actor: fx.alice, SourceRoom: fx.subReq})
	if err != nil {
		t.Fatalf("model create parameters: %v", err)
	}
	for _, p := range params {
		if p.Name == "destination" {
			t.Fatalf("single-destination create exposed a model destination choice: %+v", params)
		}
	}

	if _, err := createForTest(fx.f, ctx, userCtx(fx.alice, fx.subReq, map[string]string{"visibility": "private"})); err != nil {
		t.Fatalf("create in configured root destination: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	subInfo, _ := fx.fx.Bot.RoomInfo(fx.sub1)
	if _, ok := subInfo.SpaceChildren[roomID]; !ok {
		t.Fatal("room was not linked directly under the configured Space")
	}
	rec, ok, err := fx.f.getRecord(ctx, fx.alice)
	if err != nil || !ok || rec.DestinationID != string(fx.sub1) || rec.SpaceID != string(fx.sub1) {
		t.Fatalf("room record = %+v ok=%v err=%v", rec, ok, err)
	}

	if _, err := createForTest(fx.f, ctx, userCtx(fx.bob, fx.subReq, map[string]string{"visibility": "public"})); err != nil {
		t.Fatalf("public create in configured root destination: %v", err)
	}
	publicID := fx.hs.CreatedRooms()[len(fx.hs.CreatedRooms())-1]
	publicInfo, _ := fx.fx.Bot.RoomInfo(publicID)
	if publicInfo.JoinRules.Rule != event.JoinRuleRestricted || len(publicInfo.JoinRules.Allows) != 1 || publicInfo.JoinRules.Allows[0] != fx.sub1 {
		t.Fatalf("public join rules = %+v, want restricted to configured Space", publicInfo.JoinRules)
	}
}

func TestModelParametersExposeOnlyConfiguredDestinationPhrases(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	fx.fx.Bot.UpdateRoomMeta(fx.sub2, func(info *matrix.RoomInfo) { info.Name = "Voice Channel" })
	ctx := context.Background()

	params, err := fx.f.modelCreateParameters(ctx, framework.TargetQuery{Actor: fx.alice, SourceRoom: fx.global})
	if err != nil {
		t.Fatalf("model create parameters: %v", err)
	}
	var destination *framework.Parameter
	for i := range params {
		if params[i].Name == "destination" {
			destination = &params[i]
		}
	}
	if destination == nil || !destination.Required || !destination.Phrases || destination.Type != framework.ParameterEnum {
		t.Fatalf("multi-destination model parameter = %+v (all=%+v)", destination, params)
	}
	if strings.Join(destination.Values, "|") != "Gaming|Voice Channel" {
		t.Fatalf("destination choices = %v", destination.Values)
	}
	spec := framework.CommandSpec{Parameters: params}
	if _, err := spec.ValidateArguments(map[string]string{"visibility": "public", "destination": "Voice Channel"}); err != nil {
		t.Fatalf("phrase destination rejected: %v", err)
	}
	if _, err := spec.ValidateArguments(map[string]string{"visibility": "public", "destination": "Invented Room"}); err == nil {
		t.Fatal("unconfigured destination passed model argument validation")
	}

	bound, err := fx.f.modelCreateParameters(ctx, framework.TargetQuery{Actor: fx.alice, SourceRoom: fx.subReq})
	if err != nil {
		t.Fatalf("bound model create parameters: %v", err)
	}
	for _, p := range bound {
		if p.Name == "destination" {
			t.Fatalf("bound request channel exposed destination choice: %+v", bound)
		}
	}

	move, err := fx.f.modelMoveParameters(ctx, framework.TargetQuery{Actor: fx.alice, SourceRoom: fx.global})
	if err != nil {
		t.Fatalf("model move parameters: %v", err)
	}
	if len(move) != 1 || move[0].Name != "subspace" || strings.Join(move[0].Values, "|") != "Gaming|Voice Channel" {
		t.Fatalf("move choices = %+v", move)
	}
}

func TestCreatePreflightRejectsInvalidDestinationAndInviteeBeforeCreation(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	ctx := context.Background()
	unknown := userCtx(fx.alice, fx.global, map[string]string{"visibility": "private", "destination": "Ghost", "users": "bob"})
	if err := fx.f.preflightCreate(ctx, unknown); err == nil || !strings.Contains(err.Error(), "unknown destination") {
		t.Fatalf("unknown destination preflight error = %v", err)
	}
	outsider := userCtx(fx.alice, fx.global, map[string]string{"visibility": "private", "destination": "Gaming", "users": "outsider"})
	if err := fx.f.preflightCreate(ctx, outsider); err == nil || !strings.Contains(err.Error(), "not a member") {
		t.Fatalf("outsider preflight error = %v", err)
	}
	if len(fx.hs.CreatedRooms()) != 0 {
		t.Fatal("preflight created rooms")
	}
}

func TestVoiceCreateSkipsAssistantConfirmationOnly(t *testing.T) {
	f := New(12)
	for _, spec := range f.commands() {
		switch spec.Name {
		case "create":
			if !spec.SkipConfirmation || spec.Preflight == nil || spec.ModelParameters == nil {
				t.Fatalf("create spec lacks direct/preflight/model resolver metadata: %+v", spec)
			}
		default:
			if spec.SkipConfirmation {
				t.Fatalf("command %s unexpectedly skips confirmation", spec.Name)
			}
		}
	}
}

func TestSetupAndEnableWorkFromDirectMessage(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.hs.SetMemberState(fx.sub1, fx.alice, event.MembershipJoin)
	ctx := context.Background()
	dmCtx := func(args map[string]string) *framework.CommandContext {
		return &framework.CommandContext{
			Feature: Key, Actor: fx.owner, Role: framework.Owner, InDM: true,
			SourceRoom: id.RoomID("!dm:test"),
			Target:     framework.Target{Kind: framework.KindSpace, ID: fx.sub1},
			Arguments:  framework.Arguments(args),
		}
	}
	// Enabling an unconfigured Space fails in preflight, before confirmation.
	enableCtx := dmCtx(nil)
	if err := fx.f.preflightEnable(ctx, enableCtx); err == nil || !strings.Contains(err.Error(), "configure a destination Space") {
		t.Fatalf("enable preflight without destination = %v", err)
	}
	// A direct-chat setup without a request channel asks for it.
	if err := fx.f.preflightSetup(ctx, dmCtx(nil)); err == nil || !strings.Contains(err.Error(), "which text channel") || !strings.Contains(err.Error(), "Gaming Requests") {
		t.Fatalf("DM setup without room = %v", err)
	}
	// Omitting the destination uses the selected Space itself; the request
	// channel is named explicitly from the DM.
	setupCtx := dmCtx(map[string]string{"room": "Gaming Requests"})
	if err := fx.f.preflightSetup(ctx, setupCtx); err != nil {
		t.Fatalf("DM setup preflight: %v", err)
	}
	resp, err := fx.f.cmdSetup(ctx, setupCtx)
	if err != nil || !strings.Contains(resp.Text, "Temporary voice rooms are ready") {
		t.Fatalf("DM setup response=%q err=%v", resp.Text, err)
	}
	setting, ok, err := fx.f.loadSpaceConfig(ctx, fx.sub1)
	if err != nil || !ok || !setting.Enabled || len(setting.Config.Destinations) != 1 || setting.Config.Destinations[0] != string(fx.sub1) {
		t.Fatalf("DM setup config = %+v ok=%v err=%v", setting, ok, err)
	}
	channel, ok := setting.Config.channelForRoom(string(fx.subReq))
	if !ok || channel.SubspaceID != "" {
		t.Fatalf("DM setup request channel = %+v ok=%v", channel, ok)
	}
	params, err := fx.f.modelSetupParameters(ctx, framework.TargetQuery{Actor: fx.owner, SourceRoom: "!dm:test", InDM: true})
	if err != nil || len(params) != 2 || params[1].Name != "room" || !params[1].Required {
		t.Fatalf("DM model setup parameters = %+v err=%v", params, err)
	}
	if _, err := createForTest(fx.f, ctx, userCtx(fx.alice, fx.subReq, map[string]string{"visibility": "private"})); err != nil {
		t.Fatalf("create after DM setup: %v", err)
	}
}

func TestCreatedRoomTracksStandardMatrixRTCMembershipWithoutManualSlot(t *testing.T) {
	fx := newFixture(t, 12, false)
	fx.configure(t, "")
	ctx := context.Background()
	if _, err := createForTest(fx.f, ctx, userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err != nil {
		t.Fatalf("create: %v", err)
	}
	roomID := fx.hs.CreatedRooms()[0]
	testsupport.Member(t, fx.fx.Bot, roomID, fx.alice, "join")
	now := fx.clock.Now()
	evt := &event.Event{
		ID: "$rtc-join", RoomID: roomID, Sender: fx.alice,
		Type:      event.Type{Type: "m.rtc.member"},
		Timestamp: now.UnixMilli(),
		Sticky:    &event.Sticky{Duration: jsontime.MS(10 * time.Minute)},
		Content: event.Content{Raw: map[string]any{
			"slot_id":            framework.RTCCallSlotIDCompat,
			"msc4354_sticky_key": "member-1",
			"application":        map[string]any{"type": framework.RTCCallApplicationType, "intent": "m.audio"},
			"member": map[string]any{
				"user_id": string(fx.alice), "device_id": "DEVICE", "id": "member-1", "membership": "join",
			},
		}},
	}
	fx.fx.Bot.RecordEvent(ctx, evt)
	fx.clock.Advance(2 * time.Minute)
	fx.f.reconcile(ctx)
	if _, ok, err := fx.f.getRecord(ctx, fx.alice); err != nil || !ok {
		t.Fatalf("active MatrixRTC participant did not keep room alive: ok=%v err=%v", ok, err)
	}
}

func TestModelCapabilitiesFollowConfigurationState(t *testing.T) {
	fx := newFixture(t, 1, false)
	specs := make(map[string]framework.CommandSpec)
	for _, spec := range fx.f.commands() {
		specs[spec.Name] = spec
	}
	if _, ok := specs["status"]; ok {
		t.Fatal("voice status remains a registered command")
	}
	ctx := context.Background()
	target := framework.CommandContext{Target: framework.Target{Kind: framework.KindSpace, ID: fx.root}, Arguments: framework.Arguments{}}
	state := func(name string) bool {
		t.Helper()
		spec, ok := specs[name]
		if !ok || spec.Applicable == nil {
			t.Fatalf("command %s has no applicability", name)
		}
		return spec.Applicable(ctx, &target)
	}
	if !state("setup") || state("enable") || state("disable") {
		t.Fatalf("unconfigured capabilities = setup:%v enable:%v disable:%v", state("setup"), state("enable"), state("disable"))
	}
	for _, name := range []string{"setup", "enable", "disable"} {
		if !specs[name].DirectOnly {
			t.Fatalf("management command %s is not direct-chat only", name)
		}
	}
	for _, name := range []string{"create", "invite", "move", "close", "mine"} {
		if specs[name].DirectOnly {
			t.Fatalf("member command %s is restricted to direct chats", name)
		}
	}

	fx.configure(t, "voice-")
	if state("setup") || state("enable") || !state("disable") {
		t.Fatalf("enabled capabilities = setup:%v enable:%v disable:%v", state("setup"), state("enable"), state("disable"))
	}
	if _, err := fx.f.cmdDisable(ctx, adminCtx(fx.owner, fx.root, nil)); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if state("setup") || !state("enable") || state("disable") {
		t.Fatalf("configured disabled capabilities = setup:%v enable:%v disable:%v", state("setup"), state("enable"), state("disable"))
	}
	if _, err := fx.f.cmdEnable(ctx, adminCtx(fx.owner, fx.root, nil)); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if state("setup") || state("enable") || !state("disable") {
		t.Fatalf("re-enabled capabilities = setup:%v enable:%v disable:%v", state("setup"), state("enable"), state("disable"))
	}

	spec := specs["enable"]
	resolver := spec.ResolveTargets
	if resolver == nil {
		t.Fatal("configured voice commands lack a management scope resolver")
	}
	targets, err := resolver(ctx, framework.TargetQuery{})
	if err != nil {
		t.Fatalf("resolve targets: %v", err)
	}
	if len(targets) != 1 || targets[0].ID != fx.root {
		t.Fatalf("configured targets = %+v, want only parent Space %s", targets, fx.root)
	}
}

func TestChatContextAndApplicabilityReflectLiveVoiceState(t *testing.T) {
	fx := newFixture(t, 12, false)
	ctx := context.Background()
	query := func(room id.RoomID) framework.TargetQuery {
		return framework.TargetQuery{Actor: fx.alice, SourceRoom: room}
	}
	if facts := fx.f.chatContext(ctx, query(fx.global)); len(facts) != 0 {
		t.Fatalf("unconfigured group channel exposed voice context: %q", facts)
	}
	if dmFacts := strings.Join(fx.f.chatContext(ctx, framework.TargetQuery{
		Actor: fx.alice, SourceRoom: id.RoomID("!dm:test"), InDM: true,
	}), " | "); !strings.Contains(dmFacts, "not in a direct chat") {
		t.Fatalf("unconfigured DM context facts = %q", dmFacts)
	}
	if fx.f.createApplicable(ctx, userCtx(fx.alice, fx.global, nil)) {
		t.Fatal("create was applicable before configuration")
	}
	if fx.f.inviteApplicable(ctx, userCtx(fx.alice, fx.global, nil)) ||
		fx.f.moveApplicable(ctx, userCtx(fx.alice, fx.global, nil)) ||
		fx.f.closeApplicable(ctx, userCtx(fx.alice, fx.global, nil)) {
		t.Fatal("room management was applicable without a room")
	}

	fx.configure(t, "")
	facts := strings.Join(fx.f.chatContext(ctx, query(fx.global)), " | ")
	for _, want := range []string{"request channel", "do not currently have a temporary voice room"} {
		if !strings.Contains(facts, want) {
			t.Fatalf("configured context facts missing %q: %q", want, facts)
		}
	}
	if !fx.f.createApplicable(ctx, userCtx(fx.alice, fx.global, nil)) {
		t.Fatal("create was not applicable in a configured request channel")
	}
	if fx.f.inviteApplicable(ctx, userCtx(fx.alice, fx.global, nil)) ||
		fx.f.moveApplicable(ctx, userCtx(fx.alice, fx.global, nil)) ||
		fx.f.closeApplicable(ctx, userCtx(fx.alice, fx.global, nil)) {
		t.Fatal("room management was applicable before creating a room")
	}

	if _, err := createForTest(fx.f, ctx, userCtx(fx.alice, fx.global, map[string]string{
		"visibility": "private", "subspace": "Gaming",
	})); err != nil {
		t.Fatalf("create room: %v", err)
	}
	facts = strings.Join(fx.f.chatContext(ctx, query(fx.global)), " | ")
	for _, want := range []string{
		"Your temporary voice room: voice-Alice (private, active, in Gaming, invites 0/12)",
		"Creating another is unavailable",
		"use voice_invite for named users",
		"request channel",
	} {
		if !strings.Contains(facts, want) {
			t.Fatalf("owned-room context missing %q: %q", want, facts)
		}
	}
	if fx.f.createApplicable(ctx, userCtx(fx.alice, fx.global, nil)) {
		t.Fatal("create stayed applicable for an owner with an active room")
	}
	if !fx.f.inviteApplicable(ctx, userCtx(fx.alice, fx.global, nil)) ||
		!fx.f.moveApplicable(ctx, userCtx(fx.alice, fx.global, nil)) ||
		!fx.f.closeApplicable(ctx, userCtx(fx.alice, fx.global, nil)) {
		t.Fatal("owned-room management was not applicable")
	}
	if fx.f.inviteApplicable(ctx, userCtx(fx.bob, fx.global, nil)) ||
		fx.f.closeApplicable(ctx, userCtx(fx.bob, fx.global, nil)) {
		t.Fatal("another member was offered management of the owner's room")
	}

	dmFacts := strings.Join(fx.f.chatContext(ctx, framework.TargetQuery{
		Actor: fx.alice, SourceRoom: id.RoomID("!dm:test"), InDM: true,
	}), " | ")
	if !strings.Contains(dmFacts, "not in a direct chat") {
		t.Fatalf("DM context facts = %q", dmFacts)
	}
	// A protected room is never described by the provider.
	protected := id.RoomID("!protected-voice:test")
	testsupport.Room(t, fx.fx.Bot, protected, "Protected", "room", event.JoinRuleInvite, fx.owner,
		map[id.UserID]int{fx.owner: 100, fx.fx.Bot.UserID(): 100, "@conduit:test": 100})
	if facts := fx.f.chatContext(ctx, framework.TargetQuery{
		Actor: fx.alice, SourceRoom: protected,
	}); len(facts) != 0 {
		t.Fatalf("protected room context leaked: %+v", facts)
	}
}
