package im

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	"github.com/webitel/engine/pkg/wbt"
	"github.com/webitel/wlog"

	thread "github.com/webitel/call_center/gen/im/api/gateway/v1"
	"github.com/webitel/call_center/model"
)

type fakeThreads struct {
	thread.ThreadManagementClient

	thr *thread.Thread
	req *thread.GetThreadRequest
}

func (f *fakeThreads) Get(_ context.Context, in *thread.GetThreadRequest, _ ...grpc.CallOption) (*thread.Thread, error) {
	f.req = in

	return f.thr, nil
}

func newTestClient(api thread.ThreadManagementClient) *Client {
	cm := NewClient("", nil, wlog.NewLogger(&wlog.LoggerConfiguration{}), nil)
	cm.Client = &wbt.Client[thread.ThreadManagementClient]{Api: api}

	return cm
}

func identityLinked(threadID string) model.IMMessage {
	return model.IMMessage{
		ThreadID: threadID,
		System: &model.IMSystem{
			Type: model.IMSystemTypeIdentityLinked,
			Metadata: model.IMSystemMetadata{
				SourceMemberID: "guest-member",
				SourceSub:      "guest-sub",
				TargetMemberID: "jwt-member",
				TargetSub:      "jwt-sub",
				TargetIss:      "https://idp",
				TargetName:     "John",
			},
		},
	}
}

func TestIdentityLinkedRelinksClientWithoutCancel(t *testing.T) {
	cm := newTestClient(nil)
	sess := cm.NewSession(context.Background(), 1, "t1", "bot-sub", "guest-sub", "guest-member", 10)

	cm.handleEvent(sess, identityLinked("t1"))

	if got := sess.ClientMemberID(); got != "jwt-member" {
		t.Fatalf("client member id = %q", got)
	}

	if got := sess.ClientSub(); got != "jwt-sub" {
		t.Fatalf("client sub = %q", got)
	}

	select {
	case <-sess.Done():
		t.Fatal("session canceled on identity_linked")
	default:
	}
}

func TestIdentityLinkedOtherSourceIgnored(t *testing.T) {
	cm := newTestClient(nil)
	sess := cm.NewSession(context.Background(), 1, "t1", "bot-sub", "other-sub", "other-member", 10)

	cm.handleEvent(sess, identityLinked("t1"))

	if sess.ClientMemberID() != "other-member" || sess.ClientSub() != "other-sub" {
		t.Fatalf("unrelated session changed: %q %q", sess.ClientMemberID(), sess.ClientSub())
	}

	select {
	case <-sess.Done():
		t.Fatal("session canceled")
	default:
	}
}

func TestIdentityLinkedNewClientMessagesCountAsActivity(t *testing.T) {
	cm := newTestClient(nil)
	sess := cm.NewSession(context.Background(), 1, "t1", "bot-sub", "guest-sub", "guest-member", 10)
	cm.handleEvent(sess, identityLinked("t1"))

	// The client was silent for an hour.
	sess.lastMessageAtFromMember = model.GetMillis() - 3600*1000
	if sess.MemberIdleMessage() < 3600 {
		t.Fatalf("precondition: member idle = %d", sess.MemberIdleMessage())
	}

	cm.handleEvent(sess, model.IMMessage{ThreadID: "t1", From: model.IMEndpoint{Sub: "jwt-sub"}, Text: "hi"})

	// isClientIdle compares MemberIdleMessage with max_idle_client.
	if idle := sess.MemberIdleMessage(); idle > 1 {
		t.Fatalf("new client's message not counted: member idle = %d", idle)
	}
}

func TestMemberRemovedNewClientCancels(t *testing.T) {
	cm := newTestClient(nil)
	sess := cm.NewSession(context.Background(), 1, "t1", "bot-sub", "guest-sub", "guest-member", 10)
	cm.handleEvent(sess, identityLinked("t1"))

	// The old guest id no longer ends the session.
	cm.handleEvent(sess, model.IMMessage{ThreadID: "t1", System: &model.IMSystem{
		Type:     model.IMSystemTypeMemberRemoved,
		Metadata: model.IMSystemMetadata{RemovedMemberId: "guest-member"},
	}})

	select {
	case <-sess.Done():
		t.Fatal("session canceled by removal of the replaced guest")
	default:
	}

	cm.handleEvent(sess, model.IMMessage{ThreadID: "t1", System: &model.IMSystem{
		Type:     model.IMSystemTypeMemberRemoved,
		Metadata: model.IMSystemMetadata{RemovedMemberId: "jwt-member"},
	}})

	select {
	case <-sess.Done():
	default:
		t.Fatal("session not canceled when the linked client left")
	}
}

func TestThreadMergedCancelsAbsorbedSession(t *testing.T) {
	cm := newTestClient(nil)

	survivor := cm.NewSession(context.Background(), 1, "survivor", "bot-sub", "guest-sub", "guest-member", 10)
	cm.handleEvent(survivor, model.IMMessage{ThreadID: "survivor", System: &model.IMSystem{
		Type:     model.IMSystemTypeThreadMerged,
		Metadata: model.IMSystemMetadata{AbsorbedThreadID: "absorbed", SurvivorThreadID: "survivor"},
	}})

	select {
	case <-survivor.Done():
		t.Fatal("survivor session canceled by thread_merged of another thread")
	default:
	}

	absorbed := cm.NewSession(context.Background(), 1, "absorbed", "bot-sub", "jwt-sub", "jwt-member", 11)
	cm.handleEvent(absorbed, model.IMMessage{ThreadID: "absorbed", System: &model.IMSystem{
		Type:     model.IMSystemTypeThreadMerged,
		Metadata: model.IMSystemMetadata{AbsorbedThreadID: "absorbed", SurvivorThreadID: "survivor"},
	}})

	select {
	case <-absorbed.Done():
	default:
		t.Fatal("absorbed thread session not canceled on thread_merged")
	}
}

func member(id, sub, iss string, role thread.ThreadRole, bot bool) *thread.ThreadMember {
	return &thread.ThreadMember{
		Id:      id,
		Role:    role,
		Contact: &thread.Contact{Sub: sub, Iss: iss, IsBot: bot},
	}
}

func TestReconcileClientPicksCurrentOwner(t *testing.T) {
	api := &fakeThreads{thr: &thread.Thread{Id: "t1", Members: []*thread.ThreadMember{
		member("bot-member", "bot-sub", "bot", thread.ThreadRole_ROLE_OWNER, true),
		member("agent-member", "42", "webitel", thread.ThreadRole_ROLE_MEMBER, false),
		member("jwt-member", "jwt-sub", "https://idp", thread.ThreadRole_ROLE_OWNER, false),
	}}}
	cm := newTestClient(api)
	sess := cm.NewSession(context.Background(), 1, "t1", "bot-sub", "guest-sub", "guest-member", 10)

	changed, err := sess.ReconcileClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if !changed || sess.ClientMemberID() != "jwt-member" || sess.ClientSub() != "jwt-sub" {
		t.Fatalf("changed=%v member=%q sub=%q", changed, sess.ClientMemberID(), sess.ClientSub())
	}

	if api.req.GetId() != "t1" {
		t.Fatalf("thread id = %q", api.req.GetId())
	}
}

func TestReconcileClientKeepsStoredClient(t *testing.T) {
	api := &fakeThreads{thr: &thread.Thread{Id: "t1", Members: []*thread.ThreadMember{
		member("bot-member", "bot-sub", "bot", thread.ThreadRole_ROLE_OWNER, true),
		member("guest-member", "guest-sub", "im", thread.ThreadRole_ROLE_OWNER, false),
	}}}
	cm := newTestClient(api)
	sess := cm.NewSession(context.Background(), 1, "t1", "bot-sub", "guest-sub", "guest-member", 10)

	changed, err := sess.ReconcileClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if changed || sess.ClientMemberID() != "guest-member" || sess.ClientSub() != "guest-sub" {
		t.Fatalf("changed=%v member=%q sub=%q", changed, sess.ClientMemberID(), sess.ClientSub())
	}
}

func TestReconcileClientNoCandidate(t *testing.T) {
	api := &fakeThreads{thr: &thread.Thread{Id: "t1", Members: []*thread.ThreadMember{
		member("bot-member", "bot-sub", "bot", thread.ThreadRole_ROLE_OWNER, true),
	}}}
	cm := newTestClient(api)
	sess := cm.NewSession(context.Background(), 1, "t1", "bot-sub", "guest-sub", "guest-member", 10)

	if changed, _ := sess.ReconcileClient(context.Background()); changed || sess.ClientMemberID() != "guest-member" {
		t.Fatalf("changed=%v member=%q", changed, sess.ClientMemberID())
	}
}
