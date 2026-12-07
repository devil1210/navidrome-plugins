package youtubei

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInnerTubeSearchAndBrowse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["context"]; !ok {
			t.Fatalf("missing InnerTube client context")
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := NewClient()
	c.baseURL = srv.URL

	if _, err := c.SearchAlbums(context.Background(), "Billy Joel 52nd Street"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Browse(context.Background(), "MPREb_123"); err != nil {
		t.Fatal(err)
	}
}
