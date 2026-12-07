package runner

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
)

// RunCommand executes a subprocess in its own process group (on Linux) so
// context cancellation/timeouts cleanly reap child trees (e.g. yt-dlp + deno/ffmpeg).
func RunCommand(ctx context.Context, dir string, extraEnv []string, name string, args ...string) error {
	return RunCommandWithInput(ctx, dir, extraEnv, nil, nil, name, args...)
}

// RunCommandWithInput runs a subprocess with optional stdin bytes and line-by-line stdout callback.
func RunCommandWithInput(
	ctx context.Context,
	dir string,
	extraEnv []string,
	stdinData []byte,
	onLine func(string),
	name string,
	args ...string,
) error {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	if len(stdinData) > 0 {
		cmd.Stdin = bytes.NewReader(stdinData)
	}
	configureProcessGroup(cmd)

	if onLine == nil {
		return cmd.Run()
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		onLine(scanner.Text())
	}
	return cmd.Wait()
}
