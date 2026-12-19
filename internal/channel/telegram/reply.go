package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Button is one inline keyboard button. Data (callback_data) is at most 64 bytes.
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// Callback is a simplified callback_query update (an inline button tap).
type Callback struct {
	UpdateID   int64
	ID         string // callback query id, for AnswerCallback
	FromID     int64  // user who tapped
	Data       string
	ChatID     int64 // chat of the message the button belongs to (0 if unknown)
	MessageID  int64
	HasMessage bool
}

// GetCallbacks long-polls getUpdates for callback_query updates with
// update_id >= offset. next is the offset to use for the following call
// (one past the highest update_id seen, or offset when there were none).
func (n *Notifier) GetCallbacks(ctx context.Context, offset int64, timeoutSec int) (cbs []Callback, next int64, err error) {
	res, err := n.call(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": timeoutSec, "allowed_updates": []string{"callback_query"},
	})
	if err != nil {
		return nil, offset, err
	}
	var raw []struct {
		UpdateID      int64 `json:"update_id"`
		CallbackQuery *struct {
			ID   string `json:"id"`
			Data string `json:"data"`
			From struct {
				ID int64 `json:"id"`
			} `json:"from"`
			Message *struct {
				MessageID int64 `json:"message_id"`
				Chat      struct {
					ID int64 `json:"id"`
				} `json:"chat"`
			} `json:"message"`
		} `json:"callback_query"`
	}
	if err := json.Unmarshal(res, &raw); err != nil {
		return nil, offset, errors.New("telegram getUpdates: invalid result")
	}
	next = offset
	for _, r := range raw {
		if r.UpdateID >= next {
			next = r.UpdateID + 1
		}
		q := r.CallbackQuery
		if q == nil {
			continue
		}
		cb := Callback{UpdateID: r.UpdateID, ID: q.ID, FromID: q.From.ID, Data: q.Data}
		if q.Message != nil {
			cb.HasMessage, cb.ChatID, cb.MessageID = true, q.Message.Chat.ID, q.Message.MessageID
		}
		cbs = append(cbs, cb)
	}
	return cbs, next, nil
}

// AnswerCallback acknowledges a button tap and shows text as a toast.
func (n *Notifier) AnswerCallback(ctx context.Context, id, text string) error {
	_, err := n.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text})
	return err
}

// EditMessage replaces the HTML text of a sent message and removes its inline keyboard.
func (n *Notifier) EditMessage(ctx context.Context, chatID, messageID, htmlText string) error {
	return n.EditMessageKeyboard(ctx, chatID, messageID, htmlText, nil)
}

// EditMessageKeyboard replaces the HTML text of a sent message and its inline
// keyboard by kb (none when empty).
func (n *Notifier) EditMessageKeyboard(ctx context.Context, chatID, messageID, htmlText string, kb [][]Button) error {
	if kb == nil {
		kb = [][]Button{}
	}
	_, err := n.call(ctx, "editMessageText", map[string]any{
		"chat_id":                  chatID,
		"message_id":               json.Number(strings.TrimSpace(messageID)),
		"text":                     htmlText,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
		"reply_markup":             map[string]any{"inline_keyboard": kb},
	})
	return err
}

// Escape HTML-escapes s for use in a message body.
func Escape(s string) string { return esc(s) }
