package queue

import (
	"context"
	"slices"
	"testing"

	"github.com/webitel/engine/pkg/wbt/chat_manager"
	"github.com/webitel/wlog"

	"github.com/webitel/call_center/chat"
	"github.com/webitel/call_center/model"
	"github.com/webitel/call_center/store"
	"github.com/webitel/call_center/utils"
)

type fakeChatApp struct {
	App

	chats *chat.ChatManager
}

func (a *fakeChatApp) GetChat(id string, attemptID int64) (*chat.Conversation, *model.AppError) {
	return a.chats.GetAttemptConversation(id, attemptID)
}

type fakeReportingStore struct {
	store.Store
	store.MemberStore
}

func (s *fakeReportingStore) Member() store.MemberStore { return s }

func (s *fakeReportingStore) CallbackReporting(int64, *model.AttemptCallback, uint, uint64, bool) (*model.AttemptReportingResult, *model.AppError) {
	channel, agentCallId := model.QueueChannelChat, "agent-channel"

	return &model.AttemptReportingResult{Channel: &channel, AgentCallId: &agentCallId}, nil
}

type fakeChatClient struct {
	chat_manager.ChatManager
	chat_manager.Chat

	leftUserIds []int64
}

func (c *fakeChatClient) Client() (chat_manager.Chat, error) { return c, nil }

func (c *fakeChatClient) InviteToConversation(context.Context, int64, int64, string, string, string, string, int, map[string]string) (string, error) {
	return "invite", nil
}

func (c *fakeChatClient) Leave(userID int64, _, _ string, _ chat_manager.LeaveCause) error {
	c.leftUserIds = append(c.leftUserIds, userID)

	return nil
}

const reportingConversationId = "652ebbf2-81cd-49ca-9d6a-5be1b867c2b8"

func newChatReportingManager(waitChannelClose bool) (*Manager, *chat.ChatManager, *fakeChatClient) {
	log := wlog.NewLogger(&wlog.LoggerConfiguration{})
	client := &fakeChatClient{}
	chats := chat.NewChatManager(client, nil, log)

	return &Manager{
		app:              &fakeChatApp{chats: chats},
		store:            &fakeReportingStore{},
		membersCache:     utils.NewLruWithParams(10, "Members", 0, ""),
		waitChannelClose: waitChannelClose,
		log:              log,
	}, chats, client
}

func joinChat(t *testing.T, qm *Manager, chats *chat.ChatManager, attemptID, agentUserID int64) (*Attempt, *chat.Conversation) {
	t.Helper()

	conv, err := chats.NewConversation(1, attemptID, reportingConversationId, "inviter", "user", nil)
	if err != nil {
		t.Fatalf("creating conversation: %v", err)
	}

	if err = conv.InviteInternal(t.Context(), agentUserID, 30, "queue", nil); err != nil {
		t.Fatalf("inviting agent: %v", err)
	}

	attempt := NewAttempt(t.Context(), &model.MemberAttempt{Id: attemptID}, qm.log)
	attempt.channel = model.QueueChannelChat
	attempt.queue = &InboundChatQueue{BaseQueue: BaseQueue{queueManager: qm, log: qm.log}}
	attempt.memberChannel = conv.MemberSession()
	attempt.agentChannel = conv.MemberSession()

	qm.wg.Add(1)
	qm.membersCache.AddWithDefaultExpires(attemptID, attempt)

	return attempt, conv
}

func TestReportingAttempt_FormClosesOwnOpenChat(t *testing.T) {
	t.Parallel()

	qm, chats, client := newChatReportingManager(false)
	attempt, conv := joinChat(t, qm, chats, 1, 101)

	if err := qm.ReportingAttempt(attempt.Id(), model.AttemptCallback{Status: "success"}, false, false); err != nil {
		t.Fatalf("reporting attempt: %v", err)
	}

	if !slices.Equal(client.leftUserIds, []int64{101}) {
		t.Fatalf("users told to leave = %v, want [101]", client.leftUserIds)
	}

	if conv.ReportingAt() == 0 {
		t.Fatal("conversation is not marked as reported")
	}
}

func TestReportingAttempt_LateFormKeepsRequeuedChat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		waitChannelClose bool
		draft            bool
		transferred      bool
	}{
		{name: "form"},
		{name: "form with wait channel close", waitChannelClose: true},
		{name: "draft", draft: true},
		{name: "form after transfer", transferred: true},
		{name: "form after transfer with wait channel close", waitChannelClose: true, transferred: true},
		{name: "draft after transfer", draft: true, transferred: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			qm, chats, client := newChatReportingManager(tt.waitChannelClose)

			first, firstConv := joinChat(t, qm, chats, 1, 101)
			firstConv.SetStop()
			chats.RemoveConversation(firstConv)
			first.SetState(model.MemberStateProcessing)

			if tt.transferred {
				first.MarkTransferred()
			}

			second, secondConv := joinChat(t, qm, chats, 2, 102)

			if err := qm.ReportingAttempt(first.Id(), model.AttemptCallback{Status: "success"}, false, tt.draft); err != nil {
				t.Fatalf("reporting first attempt: %v", err)
			}

			if len(client.leftUserIds) != 0 || secondConv.ReportingAt() != 0 || !secondConv.Active() {
				t.Fatal("first attempt's report reached the second attempt's conversation")
			}

			if _, cached := qm.GetAttempt(first.Id()); cached != tt.draft {
				t.Fatalf("first attempt in cache = %v, want %v", cached, tt.draft)
			}

			if err := qm.setChannelReporting(second, "success", true); err != nil {
				t.Fatalf("reporting second attempt: %v", err)
			}

			if secondConv.ReportingAt() == 0 {
				t.Fatal("second attempt could not report its own conversation")
			}
		})
	}
}
