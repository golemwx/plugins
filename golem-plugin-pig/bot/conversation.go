package bot

import (
	history "github.com/golemwx/plugins/pig/conversation"
	messagetype "github.com/golemwx/sdk/types/message"
)

type conversationRecord = history.Record
type conversationStore = history.Store

func newConversationStore(root string) (*history.Store, error) {
	return history.NewStore(root)
}

func conversationFor(incoming *messagetype.Message) (string, bool) {
	return history.ForMessage(incoming)
}

func conversationHash(value string) string {
	return history.Hash(value)
}
