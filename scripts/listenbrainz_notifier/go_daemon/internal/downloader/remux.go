package downloader

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"jams-bot/internal/runner"
)

// TrackMetadata holds standard M4A tags applied via ffmpeg.
type TrackMetadata struct {
	Title       string
	Artist      string
	Album       string
	AlbumArtist string
	TrackNumber string
	Date        string
}

// CropCoverSquare crops and scales srcCover to a 1200x1200 1:1 JPEG atomically.
func CropCoverSquare(ctx context.Context, ffmpegBin, srcCover, dstCover string) error {
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	tmp := dstCover + ".tmp.jpg"
	args := []string{
		"-y", "-loglevel", "error",
		"-i", srcCover,
		"-vf", "crop='min(iw,ih)':'min(iw,ih)',scale=1200:1200",
		"-q:v", "2",
		tmp,
	}
	if err := runner.RunCommand(ctx, "", nil, ffmpegBin, args...); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("ffmpeg cover crop: %w", err)
	}
	return os.Rename(tmp, dstCover)
}

// RemuxM4ATagsAndCover embeds standard metadata and optional cover.jpg into audioPath atomically.
func RemuxM4ATagsAndCover(ctx context.Context, ffmpegBin, audioPath, coverPath string, meta TrackMetadata) error {
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	dir := filepath.Dir(audioPath)
	base := filepath.Base(audioPath)
	tmp := filepath.Join(dir, "."+base+".tmp.m4a")

	args := []string{"-y", "-loglevel", "error", "-i", audioPath}
	hasCover := false
	if coverPath != "" {
		if st, err := os.Stat(coverPath); err == nil && !st.IsDir() && st.Size() > 0 {
			hasCover = true
			args = append(args, "-i", coverPath)
		}
	}
	args = append(args, "-map", "0:a")
	if hasCover {
		args = append(args, "-map", "1:v", "-disposition:v:0", "attached_pic")
	}
	args = append(args, "-c", "copy", "-movflags", "+faststart")
	if meta.Title != "" {
		args = append(args, "-metadata", "title="+meta.Title)
	}
	if meta.Artist != "" {
		args = append(args, "-metadata", "artist="+meta.Artist)
	}
	if meta.Album != "" {
		args = append(args, "-metadata", "album="+meta.Album)
	}
	if meta.AlbumArtist != "" {
		args = append(args, "-metadata", "album_artist="+meta.AlbumArtist)
	}
	if meta.TrackNumber != "" {
		args = append(args, "-metadata", "track="+meta.TrackNumber)
	}
	if meta.Date != "" {
		args = append(args, "-metadata", "date="+meta.Date)
	}
	args = append(args, tmp)

	if err := runner.RunCommand(ctx, "", nil, ffmpegBin, args...); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("ffmpeg remux: %w", err)
	}
	return os.Rename(tmp, audioPath)
}

// CopyFileAtomicSMB copies src to dst via a hidden temp file in dst's directory,
// syncing and atomically renaming so Navidrome never scans a partial file over CIFS/SMB.
func CopyFileAtomicSMB(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o775); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o664)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(dst, 0o664)
	return nil
}
