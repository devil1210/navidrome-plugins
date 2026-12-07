package syncer

import (
	"context"
	"log"
	"strings"

	"jams-bot/internal/navidrome"
	"jams-bot/internal/parser"
	"jams-bot/internal/state"
)

// Options configures native Go playlist pre-flight sync checks.
type Options struct {
	Navidrome   *navidrome.Client
	State       *state.Store
	TargetNames []string
	Force       bool
}

// CheckResult summarizes whether any target playlist has unprocessed missing tracks.
type CheckResult struct {
	ChangedPlaylists []string
	NeedsWorkerSync  bool
}

// CheckNeedsSync queries Navidrome playlists natively in Go and compares missing-track
// hashes against .state.json so unchanged playlists never spawn a Python process.
func CheckNeedsSync(ctx context.Context, opts Options) (CheckResult, error) {
	var res CheckResult
	if opts.Navidrome == nil || opts.State == nil {
		return res, nil
	}

	targets := make(map[string]struct{}, len(opts.TargetNames))
	for _, n := range opts.TargetNames {
		if s := strings.ToLower(strings.TrimSpace(n)); s != "" {
			targets[s] = struct{}{}
		}
	}

	playlists, err := opts.Navidrome.GetPlaylists(ctx)
	if err != nil {
		return res, err
	}

	for _, summary := range playlists {
		if _, ok := targets[strings.ToLower(strings.TrimSpace(summary.Name))]; !ok {
			continue
		}
		pl, err := opts.Navidrome.GetPlaylist(ctx, summary.ID)
		if err != nil {
			log.Printf("syncer: error fetching playlist %s (%s): %v", summary.Name, summary.ID, err)
			continue
		}
		missingText := parser.ExtractMissingText(pl.Comment)
		if missingText == "" {
			continue
		}
		if !opts.Force && opts.State.IsAlreadyProcessed(pl.ID, missingText) {
			continue
		}
		tracks := parser.ParseMissingTracks(missingText)
		if len(tracks) == 0 {
			continue
		}
		res.ChangedPlaylists = append(res.ChangedPlaylists, pl.Name)
		res.NeedsWorkerSync = true
	}
	return res, nil
}
