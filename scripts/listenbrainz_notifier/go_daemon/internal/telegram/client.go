package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrConflict409 is returned when Telegram reports another polling instance (HTTP 409).
var ErrConflict409 = errors.New("telegram getUpdates 409 conflict: another bot instance is polling")

// Update represents a raw Telegram Bot API update.
type Update struct {
	UpdateID      int64            `json:"update_id"`
	Message       *Message         `json:"message,omitempty"`
	CallbackQuery *CallbackQuery   `json:"callback_query,omitempty"`
	Raw           json.RawMessage  `json:"-"`
}

// Message represents a minimal Telegram message.
type Message struct {
	MessageID       int64  `json:"message_id"`
	Chat            Chat   `json:"chat"`
	MessageThreadID *int64 `json:"message_thread_id,omitempty"`
	Text            string `json:"text,omitempty"`
}

// Chat represents a Telegram chat.
type Chat struct {
	ID int64 `json:"id"`
}

// CallbackQuery represents an inline keyboard callback.
type CallbackQuery struct {
	ID      string   `json:"id"`
	Data    string   `json:"data,omitempty"`
	Message *Message `json:"message,omitempty"`
}

// Client is a lightweight stdlib Telegram Bot API client.
type Client struct {
	token      string
	baseURL    string
	authChats  map[string]struct{}
	httpClient *http.Client
	pollClient *http.Client
}

// NewClient creates a Telegram client for the given bot token and authorized chat IDs.
func NewClient(token string, authorizedChatIDs []string) *Client {
	auth := make(map[string]struct{}, len(authorizedChatIDs))
	for _, id := range authorizedChatIDs {
		if s := strings.TrimSpace(id); s != "" {
			auth[s] = struct{}{}
		}
	}
	return &Client{
		token:      token,
		baseURL:    "https://api.telegram.org/bot" + token,
		authChats:  auth,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		pollClient: &http.Client{Timeout: 45 * time.Second},
	}
}

// IsAuthorized returns true if chatID is in the allowed list (or if list is empty).
func (c *Client) IsAuthorized(chatID string) bool {
	if len(c.authChats) == 0 {
		return true
	}
	_, ok := c.authChats[strings.TrimSpace(chatID)]
	return ok
}

// SendMessage sends an HTML message to chatID (optional threadID).
func (c *Client) SendMessage(ctx context.Context, chatID, threadID, text string) error {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if threadID != "" {
		if tid, err := strconv.ParseInt(threadID, 10, 64); err == nil {
			payload["message_thread_id"] = tid
		}
	}
	return c.postJSON(ctx, "sendMessage", payload, nil)
}

// AnswerCallbackQuery acknowledges an inline button press.
func (c *Client) AnswerCallbackQuery(ctx context.Context, callbackID, text string) error {
	payload := map[string]any{
		"callback_query_id": callbackID,
	}
	if text != "" {
		payload["text"] = text
	}
	return c.postJSON(ctx, "answerCallbackQuery", payload, nil)
}

func (c *Client) postJSON(ctx context.Context, method string, body any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := c.httpClient
	if method == "getUpdates" {
		client = c.pollClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusConflict {
		return ErrConflict409
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram %s HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	if out != nil {
		return json.Unmarshal(respBytes, out)
	}
	return nil
}

// PollLoop runs long-polling getUpdates until ctx is cancelled or 3 consecutive 409 Conflicts occur.
func (c *Client) PollLoop(ctx context.Context, handler func(ctx context.Context, rawUpdate json.RawMessage, parsed Update)) error {
	var offset int64
	conflicts := 0
	backoff := 2 * time.Second

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var apiResp struct {
			OK     bool              `json:"ok"`
			Result []json.RawMessage `json:"result"`
		}
		err := c.postJSON(ctx, "getUpdates", map[string]any{
			"offset":  offset,
			"timeout": 30,
		}, &apiResp)

		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, ErrConflict409) {
				conflicts++
				log.Printf("ERROR: Telegram getUpdates 409 Conflict (%d/3): otra instancia usando el mismo token", conflicts)
				if conflicts >= 3 {
					return ErrConflict409
				}
			} else {
				log.Printf("Telegram poll error: %v", err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			continue
		}

		conflicts = 0
		for _, raw := range apiResp.Result {
			var u Update
			if err := json.Unmarshal(raw, &u); err != nil {
				continue
			}
			u.Raw = raw
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			if handler != nil {
				handler(ctx, raw, u)
			}
		}
	}
}
