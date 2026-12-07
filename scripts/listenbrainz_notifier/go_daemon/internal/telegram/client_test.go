package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientPollConflict409FailsFast(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":409,"description":"Conflict"}`))
	}))
	defer srv.Close()

	c := NewClient("dummy", []string{"133994080"})
	c.baseURL = srv.URL

	if !c.IsAuthorized("133994080") || c.IsAuthorized("999") {
		t.Fatalf("unexpected authorization behavior")
	}

	err := c.PollLoop(context.Background(), func(_ context.Context, _ json.RawMessage, _ Update) {})
	if !errors.Is(err, ErrConflict409) {
		t.Fatalf("expected ErrConflict409, got %v", err)
	}
}
