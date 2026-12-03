package bot

import (
	"errors"
)

func (instance *pigPlugin) readMemory(conversationID string, isGroup bool) (string, error) {
	instance.mu.RLock()
	store := instance.memories
	instance.mu.RUnlock()
	if store == nil {
		return "", errors.New("记忆存储尚未就绪")
	}
	return store.Read(conversationID, isGroup)
}

func (instance *pigPlugin) searchMemory(conversationID string, isGroup bool, query string) (string, error) {
	instance.mu.RLock()
	store := instance.memories
	instance.mu.RUnlock()
	if store == nil {
		return "", errors.New("记忆存储尚未就绪")
	}
	return store.Search(conversationID, isGroup, query)
}

func (instance *pigPlugin) appendMemory(conversationID string, isGroup bool, content string) error {
	instance.mu.RLock()
	store := instance.memories
	instance.mu.RUnlock()
	if store == nil {
		return errors.New("记忆存储尚未就绪")
	}
	return store.Append(conversationID, isGroup, content)
}

func (instance *pigPlugin) resetMemory(conversationID string, isGroup bool) error {
	instance.mu.RLock()
	store := instance.memories
	instance.mu.RUnlock()
	if store == nil {
		return nil
	}
	return store.Reset(conversationID, isGroup)
}

func (instance *pigPlugin) resetAllMemory() error {
	instance.mu.RLock()
	store := instance.memories
	instance.mu.RUnlock()
	if store == nil {
		return nil
	}
	return store.ResetAll()
}
