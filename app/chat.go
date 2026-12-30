package app

import (
	"github.com/webitel/call_center/chat"
	"github.com/webitel/call_center/model"
)

func (app *App) ChatManager() *chat.ChatManager {
	return app.chatManager
}

func (app *App) GetChat(conversationID string, attemptID int64) (*chat.Conversation, *model.AppError) {
	return app.chatManager.GetAttemptConversation(conversationID, attemptID)
}
