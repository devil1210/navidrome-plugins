package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"jams-bot/internal/config"
	"jams-bot/internal/navidrome"
	"jams-bot/internal/queue"
	"jams-bot/internal/runner"
	"jams-bot/internal/scheduler"
	"jams-bot/internal/state"
	"jams-bot/internal/syncer"
	"jams-bot/internal/telegram"
	"jams-bot/internal/webhook"
	"jams-bot/internal/webui"
)

func resolvePython(workDir string) string {
	venvPy := filepath.Join(workDir, "venv", "bin", "python3")
	if _, err := os.Stat(venvPy); err == nil {
		return venvPy
	}
	return "python3"
}

func formatStatusHTML(store *queue.Store) string {
	snap := store.Snapshot()
	state := "Activo"
	if snap.Paused {
		state = "Pausado"
	}
	active := "Ninguna"
	if snap.CurrentJob != nil {
		active = snap.CurrentJob.Title
		if snap.ActiveDetails != "" {
			active += " (" + snap.ActiveDetails + ")"
		}
	}
	return fmt.Sprintf(
		"🤖 <b>Estado del Bot (Go Daemon)</b>\n• <b>Cola:</b> %s\n• <b>Descarga actual:</b> %s\n• <b>En espera:</b> %d",
		state, active, snap.PendingCount,
	)
}

func dispatchUpdateToWorker(
	ctx context.Context,
	cfg *config.Config,
	pythonBin, workerScript string,
	store *queue.Store,
	rawUpdate json.RawMessage,
) {
	uCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	err := runner.RunCommandWithInput(
		uCtx,
		cfg.WorkDir,
		nil,
		rawUpdate,
		func(line string) {
			var ev struct {
				Type string              `json:"type"`
				Job  *queue.PersistedJob `json:"job"`
			}
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "enqueue" && ev.Job != nil {
				log.Printf("➕ Enqueuing job from worker: %s (%s)", ev.Job.JobID, ev.Job.Title)
				store.Enqueue(*ev.Job)
			}
		},
		pythonBin,
		workerScript,
		"--update-stdin",
	)
	if err != nil {
		log.Printf("Update worker error: %v", err)
	}
}

func main() {
	cfgPath := flag.String("config", "", "Path to .env configuration file")
	checkMode := flag.Bool("check", false, "Run check once and exit")
	daemonMode := flag.Bool("daemon", false, "Run continuously in background daemon loop")
	botMode := flag.Bool("bot", false, "Run interactive Telegram bot daemon")
	intervalFlag := flag.Int("interval", 0, "Polling interval in minutes")
	limitFlag := flag.Int("limit", -1, "Maximum albums per sync batch")
	batchFlag := flag.Int("batch", 1, "Batch number to process")
	forceFlag := flag.Bool("force", false, "Force processing")
	dryRunFlag := flag.Bool("dry-run", false, "Dry run mode")
	sampleTextFlag := flag.String("sample-text", "", "Sample text to test")
	flag.Parse()

	_, _, _, _, _, _ = checkMode, limitFlag, batchFlag, forceFlag, dryRunFlag, sampleTextFlag

	workDir, err := os.Getwd()
	if err != nil {
		workDir = "."
	}
	if *cfgPath != "" {
		workDir = filepath.Dir(*cfgPath)
	}
	cfg := config.Load(workDir, *cfgPath)
	if *intervalFlag > 0 {
		cfg.DaemonIntervalMin = *intervalFlag
	}

	if !*botMode && !*daemonMode {
		log.Println("jams-bot Phase 1 daemon: pass --bot or --daemon to start control plane")
		return
	}

	unlock, err := initPlatform(cfg.LockFile)
	if err != nil {
		log.Fatalf("single-instance lock failed: %v", err)
	}
	defer unlock()

	store, err := queue.NewStore(cfg.QueueFile)
	if err != nil {
		log.Fatalf("failed to load download queue %s: %v", cfg.QueueFile, err)
	}
	stateStore, err := state.NewStore(cfg.StateFile)
	if err != nil {
		log.Fatalf("failed to load state %s: %v", cfg.StateFile, err)
	}
	navClient := navidrome.NewClient(cfg.NavidromeURL, cfg.NavidromeUser, cfg.NavidromePassword, cfg.NavidromePublicURL)

	pythonBin := resolvePython(cfg.WorkDir)
	workerScript := filepath.Join(cfg.WorkDir, "worker_cli.py")

	var authChats []string
	defaultChat := ""
	for _, t := range cfg.TelegramTargets {
		authChats = append(authChats, t.ChatID)
		if defaultChat == "" {
			defaultChat = t.ChatID
		}
	}

	var tgClient *telegram.Client
	if cfg.TelegramBotToken != "" {
		tgClient = telegram.NewClient(cfg.TelegramBotToken, authChats)
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	webAddr := fmt.Sprintf("0.0.0.0:%d", cfg.QueueWebPort)
	webLn, err := net.Listen("tcp", webAddr)
	if err != nil {
		log.Fatalf("failed to bind Web UI %s: %v", webAddr, err)
	}
	webSrv := &http.Server{
		Handler:           webui.NewHandler(store),
		ReadHeaderTimeout: 10 * time.Second,
	}

	hookAddr := fmt.Sprintf("0.0.0.0:%d", cfg.WebhookPort)
	hookLn, err := net.Listen("tcp", hookAddr)
	if err != nil {
		_ = webLn.Close()
		log.Fatalf("failed to bind Webhook %s: %v", hookAddr, err)
	}
	hookSrv := &http.Server{
		Handler: webhook.NewHandler(webhook.Options{
			CookiesDir:           cfg.CookiesDir,
			DiscoveryCookiesPath: cfg.DiscoveryCookiesPath,
			DefaultChatID:        defaultChat,
			OnCommand: func(cmdText, chatID string, threadID any) {
				log.Printf("Webhook command dispatched: %s (chat=%s, thread=%v)", cmdText, chatID, threadID)
				cidNum, _ := strconv.ParseInt(chatID, 10, 64)
				mock := map[string]any{
					"message": map[string]any{
						"chat":              map[string]any{"id": cidNum},
						"text":              cmdText,
						"message_thread_id": threadID,
					},
				}
				if raw, mErr := json.Marshal(mock); mErr == nil {
					go dispatchUpdateToWorker(rootCtx, cfg, pythonBin, workerScript, store, raw)
				}
			},
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 3)

	// 1. Queue Web UI (:8787)
	go func() {
		log.Printf("🌐 Queue Web UI listening on http://%s", webAddr)
		if err := webSrv.Serve(webLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("web ui: %w", err)
		}
	}()

	// 2. Webhook HTTP Server (:8085)
	go func() {
		log.Printf("🚀 Webhook HTTP server listening on http://%s", hookAddr)
		if err := hookSrv.Serve(hookLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("webhook: %w", err)
		}
	}()

	// 3. Sequential Download Queue Worker (ephemeral Python worker_cli.py per job)
	go store.StartWorker(rootCtx, func(jobCtx context.Context, job queue.PersistedJob) error {
		payload, err := json.Marshal(job)
		if err != nil {
			return err
		}
		log.Printf("⬇️ Starting ephemeral worker for job %s (%s)", job.JobID, job.Title)
		return runner.RunCommandWithInput(
			jobCtx,
			cfg.WorkDir,
			nil,
			payload,
			func(line string) {
				var ev struct {
					Type    string                 `json:"type"`
					Details string                 `json:"details"`
					Albums  []queue.PersistedAlbum `json:"albums"`
					Tracks  []queue.PersistedTrack `json:"tracks"`
				}
				if json.Unmarshal([]byte(line), &ev) == nil {
					if ev.Type == "progress" && ev.Details != "" {
						store.SetActiveDetails(job.JobID, ev.Details)
					} else if ev.Type == "job_progress" {
						store.UpdateActiveJobItems(job.JobID, ev.Albums, ev.Tracks)
					} else if ev.Type == "circuit_breaker" {
						log.Printf("⚠️ Circuit breaker activado por worker para job %s -> pausando cola", job.JobID)
						store.Pause()
					}
				}
			},
			pythonBin,
			workerScript,
			"--job-stdin",
		)
	})

	// 4. Background Sync Scheduler (native Go pre-flight check -> ephemeral Python only when changed)
	if cfg.DaemonIntervalMin > 0 {
		go scheduler.Start(rootCtx, time.Duration(cfg.DaemonIntervalMin)*time.Minute, func(sCtx context.Context) {
			_ = stateStore.Load()
			chk, chkErr := syncer.CheckNeedsSync(sCtx, syncer.Options{
				Navidrome:   navClient,
				State:       stateStore,
				TargetNames: cfg.PlaylistNames,
			})
			if chkErr != nil {
				log.Printf("Native sync pre-flight check error: %v", chkErr)
				return
			}
			if !chk.NeedsWorkerSync {
				log.Printf("⚡ Native Go sync check: playlists sin cambios, 0 procesos Python lanzados.")
				return
			}
			log.Printf("🔄 Native Go sync check detectó cambios en %v -> ejecutando worker --sync", chk.ChangedPlaylists)
			syncCtx, cancel := context.WithTimeout(sCtx, 10*time.Minute)
			defer cancel()
			if err := runner.RunCommand(syncCtx, cfg.WorkDir, nil, pythonBin, workerScript, "--sync"); err != nil {
				log.Printf("Scheduled sync error: %v", err)
			}
		})
	}

	// 5. Telegram Long-Polling Bot (if token configured and --bot active)
	if *botMode && tgClient != nil {
		go func() {
			log.Printf("🤖 Telegram Bot long-polling active")
			if err := tgClient.PollLoop(rootCtx, func(pCtx context.Context, raw json.RawMessage, u telegram.Update) {
				if u.Message != nil {
					cid := strconv.FormatInt(u.Message.Chat.ID, 10)
					if !tgClient.IsAuthorized(cid) {
						return
					}
					tid := ""
					if u.Message.MessageThreadID != nil {
						tid = strconv.FormatInt(*u.Message.MessageThreadID, 10)
					}
					txt := strings.TrimSpace(u.Message.Text)
					if strings.HasPrefix(txt, "/status") {
						_ = tgClient.SendMessage(pCtx, cid, tid, formatStatusHTML(store))
						return
					}
					if strings.HasPrefix(txt, "/") {
						go dispatchUpdateToWorker(rootCtx, cfg, pythonBin, workerScript, store, raw)
					}
					return
				}
				if u.CallbackQuery != nil {
					if u.CallbackQuery.Message != nil {
						cid := strconv.FormatInt(u.CallbackQuery.Message.Chat.ID, 10)
						if !tgClient.IsAuthorized(cid) {
							return
						}
					}
					go dispatchUpdateToWorker(rootCtx, cfg, pythonBin, workerScript, store, raw)
				}
			}); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("telegram poll: %w", err)
			}
		}()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		log.Printf("Received signal %v, shutting down cleanly...", sig)
	case srvErr := <-errCh:
		log.Printf("Fatal service error: %v", srvErr)
	}

	rootCancel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = webSrv.Shutdown(ctx)
	_ = hookSrv.Shutdown(ctx)
}
