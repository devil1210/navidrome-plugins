package parser

import (
	"regexp"
	"strings"
	"unicode"
)

// MissingTrack represents a parsed missing track entry.
type MissingTrack struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
}

var nonWordSpaceRe = regexp.MustCompile(`[^\p{L}\p{N}_\s]`)

// ExtractMissingText extracts the missing tracks line from a Navidrome playlist comment.
func ExtractMissingText(comment string) string {
	if comment == "" {
		return ""
	}
	for _, line := range strings.Split(comment, "\n") {
		line = strings.TrimSpace(line)
		if idx := strings.Index(line, "Tracks not matched "); idx >= 0 {
			return strings.TrimSpace(line[idx+len("Tracks not matched "):])
		}
		if idx := strings.Index(line, "Tracks not found in library: "); idx >= 0 {
			return strings.TrimSpace(line[idx+len("Tracks not found in library: "):])
		}
	}
	return ""
}

// ParseMissingTracks parses 'Title by Artist, Title2 by Artist2' or comma-separated track lists.
// Handles song titles containing commas (e.g. 'Boom, Boom, Boom, Boom!!').
func ParseMissingTracks(text string) []MissingTrack {
	if text == "" {
		return nil
	}
	for _, prefix := range []string{"Tracks not matched ", "Tracks not found in library: "} {
		if strings.HasPrefix(text, prefix) {
			text = strings.TrimSpace(strings.TrimPrefix(text, prefix))
		}
	}
	commaCount := strings.Count(text, ",")
	byCount := strings.Count(text, " by ")
	minThreshold := int(float64(commaCount) * 0.3)
	if minThreshold < 1 {
		minThreshold = 1
	}
	isTitleByArtist := byCount > 0 && (commaCount == 0 || byCount >= minThreshold)
	if !isTitleByArtist {
		var out []MissingTrack
		for _, item := range strings.Split(text, ",") {
			if t := strings.TrimSpace(item); t != "" {
				out = append(out, MissingTrack{Title: t, Artist: ""})
			}
		}
		return out
	}

	parts := strings.Split(text, " by ")
	if len(parts) < 2 {
		return nil
	}
	results := make([]MissingTrack, 0, len(parts)-1)
	currentTitle := strings.TrimSpace(parts[0])
	for i := 1; i < len(parts); i++ {
		seg := parts[i]
		if i == len(parts)-1 {
			results = append(results, MissingTrack{
				Title:  currentTitle,
				Artist: strings.TrimSpace(seg),
			})
		} else {
			var artist, nextTitle string
			if a, nt, ok := strings.Cut(seg, ", "); ok {
				artist, nextTitle = a, nt
			} else if a, nt, ok := strings.Cut(seg, ","); ok {
				artist, nextTitle = a, nt
			} else {
				artist = seg
			}
			results = append(results, MissingTrack{
				Title:  currentTitle,
				Artist: strings.TrimSpace(artist),
			})
			currentTitle = strings.TrimSpace(nextTitle)
		}
	}
	return results
}

func normTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// RebuildCommentWithoutTracks removes resolved tracks from a playlist comment while preserving other lines.
func RebuildCommentWithoutTracks(originalComment string, resolvedTrackTitles []string) string {
	normResolved := make(map[string]struct{}, len(resolvedTrackTitles))
	for _, t := range resolvedTrackTitles {
		if n := normTitle(t); n != "" {
			normResolved[n] = struct{}{}
		}
	}
	lines := strings.Split(originalComment, "\n")
	var newLines []string
	for _, line := range lines {
		if strings.Contains(line, "Tracks not matched") || strings.Contains(line, "Tracks not found in library:") {
			var prefix, content string
			if idx := strings.Index(line, "Tracks not found in library:"); idx >= 0 {
				prefix = "Tracks not found in library: "
				content = line[idx+len("Tracks not found in library:"):]
			} else if idx := strings.Index(line, "Tracks not matched"); idx >= 0 {
				prefix = "Tracks not matched "
				content = line[idx+len("Tracks not matched"):]
			}
			parsed := ParseMissingTracks(strings.TrimSpace(content))
			var remaining []MissingTrack
			for _, t := range parsed {
				if _, ok := normResolved[normTitle(t.Title)]; !ok {
					remaining = append(remaining, t)
				}
			}
			if len(remaining) > 0 {
				hasBy := strings.Contains(content, " by ")
				strs := make([]string, 0, len(remaining))
				for _, t := range remaining {
					if hasBy && t.Artist != "" {
						strs = append(strs, t.Title+" by "+t.Artist)
					} else {
						strs = append(strs, t.Title)
					}
				}
				newLines = append(newLines, prefix+strings.Join(strs, ", "))
			}
		} else {
			newLines = append(newLines, line)
		}
	}
	_ = nonWordSpaceRe
	return strings.TrimSpace(strings.Join(newLines, "\n"))
}
