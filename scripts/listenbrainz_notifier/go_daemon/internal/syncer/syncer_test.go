package syncer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"jams-bot/internal/navidrome"
	"jams-bot/internal/parser"
	"jams-bot/internal/state"
)

func TestCheckNeedsSyncSkipsProcessedPlaylists(t *testing.T) {
	comment := "Tracks not matched 52nd Street by Billy Joel"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/getPlaylists.view":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","playlists":{"playlist":[{"id":"pl1","name":"Daily Jams","songCount":5}]}}}`))
		case "/rest/getPlaylist.view":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","playlist":{"id":"pl1","name":"Daily Jams","comment":"` + comment + `"}}}`))
		default:
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok"}}`))
		}
	}))
	defer srv.Close()

	st, err := state.NewStore(filepath.Join(t.TempDir(), ".state.json"))
	if err != nil {
		t.Fatal(err)
	}
	nav := navidrome.NewClient(srv.URL, "admin", "pass", "")

	res, err := CheckNeedsSync(context.Background(), Options{
		Navidrome:   nav,
		State:       st,
		TargetNames: []string{"Daily Jams"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.NeedsWorkerSync || len(res.ChangedPlaylists) != 1 {
		t.Fatalf("expected NeedsWorkerSync=true on first check, got %+v", res)
	}

	missing := parser.ExtractMissingText(comment)
	if err := st.MarkProcessed("pl1", missing, nil); err != nil {
		t.Fatal(err)
	}

	res2, err := CheckNeedsSync(context.Background(), Options{
		Navidrome:   nav,
		State:       st,
		TargetNames: []string{"Daily Jams"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.NeedsWorkerSync {
		t.Fatalf("expected NeedsWorkerSync=false after MarkProcessed, got %+v", res2)
	}
}
