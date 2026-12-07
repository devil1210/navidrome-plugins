package navidrome

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSubsonicOneOrManyAndPlaylists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("u") != "admin" || r.URL.Query().Get("t") == "" || r.URL.Query().Get("s") == "" {
			t.Fatalf("missing subsonic auth params: %v", r.URL.RawQuery)
		}
		switch r.URL.Path {
		case "/rest/getPlaylists.view":
			// Single object instead of array (Subsonic quirk)
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","playlists":{"playlist":{"id":"p1","name":"Daily Jams","songCount":10}}}}`))
		case "/rest/search3.view":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","searchResult3":{"album":[{"id":"a1","name":"52nd Street","artist":"Billy Joel","songCount":9}]}}}`))
		default:
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok"}}`))
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "admin", "secret", "")
	pls, err := c.GetPlaylists(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pls) != 1 || pls[0].Name != "Daily Jams" {
		t.Fatalf("unexpected playlists: %+v", pls)
	}

	albums, err := c.SearchAlbums(context.Background(), "52nd Street", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(albums) != 1 || albums[0].Artist != "Billy Joel" {
		t.Fatalf("unexpected albums: %+v", albums)
	}
	if err := c.StartScan(context.Background(), false); err != nil {
		t.Fatal(err)
	}
}
