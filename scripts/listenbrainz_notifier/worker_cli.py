#!/usr/bin/env python3
"""
Ephemeral Python worker entrypoint invoked on-demand by the Go daemon (jams-bot).
Imports only the modules required for the requested sub-task and exits immediately,
returning 100% of Python/yt-dlp/pykakasi memory to the OS between jobs.
"""

import argparse
import json
import logging
import os
import sys
import threading
from dataclasses import asdict
from pathlib import Path

from dotenv import load_dotenv

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s",
    datefmt="%Y-%m-%d %H:%M:%S",
)
logger = logging.getLogger("listenbrainz_notifier")


def _emit(event_type: str, **payload):
    print(json.dumps({"type": event_type, **payload}, ensure_ascii=False), flush=True)


def _discover_cookies(script_dir: Path, download_music_dir: str) -> list:
    found = []
    ytdl_cookies = os.getenv("YTDL_COOKIES_PATH", "").strip()
    if ytdl_cookies and os.path.isfile(ytdl_cookies):
        if not any(k in Path(ytdl_cookies).name.lower() for k in ("discovery", "personal")):
            found.append(str(Path(ytdl_cookies).resolve()))
    parent_dir = Path(download_music_dir).parent
    for d in [
        parent_dir / "cookies",
        script_dir / "cookies",
        Path(download_music_dir) / "cookies",
        Path("/media/downloads/cookies"),
        Path("/media/music/cookies"),
    ]:
        if d.is_dir():
            for f in sorted(d.glob("*.txt")):
                if (
                    f.is_file()
                    and str(f) not in found
                    and not any(k in f.name.lower() for k in ("discovery", "personal", "backup", "_bad"))
                ):
                    found.append(str(f))
    return found


def run_job_from_stdin(script_dir: Path):
    from modules.downloader import DownloadQueue, MusicDownloader
    from modules.downloader.job_processor import process_download_job
    from modules.models import DownloadJob, ResolvedAlbum, ResolvedTrack
    from modules.navidrome import NavidromeClient
    from modules.state import StateTracker
    from modules.telegram import TelegramBotListener, TelegramSender

    raw = json.load(sys.stdin)
    albums = [
        ResolvedAlbum(
            url=a.get("url", ""),
            album_name=a.get("album_name", ""),
            artist_name=a.get("artist_name", ""),
            tracks=a.get("tracks") or [],
            resolved_tracks=a.get("resolved_tracks") or [],
            first_index=int(a.get("first_index", 999999)),
            is_single=bool(a.get("is_single", False)),
            cover_url=a.get("cover_url"),
            is_partial=bool(a.get("is_partial", False)),
            nav_present_tracks=int(a.get("nav_present_tracks", 0)),
            nav_total_tracks=int(a.get("nav_total_tracks", 0)),
            year=a.get("year"),
            original_album_name=a.get("original_album_name"),
        )
        for a in (raw.get("albums") or [])
    ]
    tracks = [
        ResolvedTrack(
            url=t.get("url", ""),
            title=t.get("title", ""),
            artist=t.get("artist", ""),
            first_index=int(t.get("first_index", 999999)),
            cover_url=t.get("cover_url"),
            album_name=t.get("album_name"),
            duration=int(t.get("duration", 0)),
        )
        for t in (raw.get("tracks") or [])
    ]
    job = DownloadJob(
        job_id=raw.get("job_id", ""),
        chat_id=str(raw.get("chat_id", "")),
        thread_id=raw.get("thread_id"),
        title=raw.get("title", ""),
        source_desc=raw.get("source_desc", ""),
        status_msg_id=raw.get("status_msg_id"),
        albums=albums,
        tracks=tracks,
    )

    download_dir = os.getenv("DOWNLOAD_MUSIC_DIR", "/var/tmp/music_downloads")
    library_dir = os.getenv("LIBRARY_MUSIC_DIR", "/media/music")
    state_tracker = StateTracker(script_dir / ".state.json")
    downloader = MusicDownloader(
        download_dir=download_dir,
        library_dir=library_dir,
        uid=int(os.getenv("DOWNLOAD_UID", "1000")),
        gid=int(os.getenv("DOWNLOAD_GID", "1000")),
        cookies_list=_discover_cookies(script_dir, download_dir),
        state_tracker=state_tracker,
    )
    navidrome = NavidromeClient(
        base_url=os.getenv("NAVIDROME_URL", "http://localhost:4533"),
        user=os.getenv("NAVIDROME_USER", "admin"),
        password=os.getenv("NAVIDROME_PASSWORD", ""),
        public_url=os.getenv("NAVIDROME_PUBLIC_URL", "https://navi.sp-core.vip"),
    )
    telegram = TelegramSender(
        bot_token=os.getenv("TELEGRAM_BOT_TOKEN", ""),
        chat_id=os.getenv("TELEGRAM_CHAT_ID", ""),
        thread_id=os.getenv("TELEGRAM_THREAD_ID") or None,
        quote_style=os.getenv("TELEGRAM_QUOTE_STYLE", "blockquote"),
    )
    listener = TelegramBotListener(
        bot_token=telegram.bot_token,
        authorized_chat_ids=[t.chat_id for t in telegram.targets],
        on_sync_command=lambda *a: None,
        on_status_command=lambda: "",
        state_tracker=state_tracker,
    )

    class _EphemeralDownloadQueue(DownloadQueue):
        def _load_queue_state(self):
            pass

        def _save_queue_state(self):
            if self.current_job:
                _emit(
                    "job_progress",
                    albums=[asdict(a) for a in (self.current_job.albums or [])],
                    tracks=[asdict(t) for t in (self.current_job.tracks or [])],
                )

        def _worker_loop(self):
            pass

        def __setattr__(self, name, value):
            super().__setattr__(name, value)
            if name == "active_details" and value:
                _emit("progress", details=str(value))

    q_bridge = _EphemeralDownloadQueue(
        downloader=downloader,
        navidrome=navidrome,
        listener=listener,
        win_dest=r"M:\music",
        bot_token=telegram.bot_token,
        telegram_sender=telegram,
        queue_file=str(script_dir / ".download_queue.json"),
        state_tracker=state_tracker,
    )
    q_bridge.current_job = job

    if not job.albums and not job.tracks and (job.source_desc or "").startswith("/add_artist "):
        from modules.resolver import UniversalResolver
        artist_query = job.source_desc[len("/add_artist "):].strip()
        _emit("progress", details=f"Resolviendo discografía de {artist_query}...")
        try:
            res = UniversalResolver().resolve_input(artist_query)
        except Exception as exc:
            logger.warning("Error resolviendo discografía de '%s': %s", artist_query, exc)
            _emit("result", ok=False, job_id=job.job_id)
            return
        if res.get("kind") not in ("artist", None) and res.get("total_albums") is None:
            logger.info("'%s' no resolvió como discografía de artista (kind=%s). Omitiendo.", artist_query, res.get("kind"))
            _emit("result", ok=True, job_id=job.job_id)
            return
        resolved_albums = res.get("albums") or []
        studio_albums = [a for a in resolved_albums if not getattr(a, "is_single", False)]
        job.albums = studio_albums or resolved_albums
        job.tracks = res.get("tracks") or []
        q_bridge._save_queue_state()
        if not job.albums and not job.tracks:
            logger.info("No se encontraron álbumes ni pistas para '%s'. Omitiendo.", artist_query)
            _emit("result", ok=True, job_id=job.job_id)
            return

    _emit("progress", details=f"Iniciando {job.title}...")
    process_download_job(q_bridge, job)
    if getattr(q_bridge, "paused", False):
        _emit("circuit_breaker")
    _emit("result", ok=True, job_id=job.job_id)


def run_sync_once(script_dir: Path):
    from modules.enricher import ListenBrainzEnricher
    from modules.navidrome import NavidromeClient
    from modules.state import StateTracker
    from modules.syncer import run_sync
    from modules.telegram import TelegramSender

    raw_names = os.getenv("PLAYLIST_NAMES", "Daily Jams,daily-jams,Discover Weekly")
    target_names = {n.strip() for n in raw_names.split(",") if n.strip()}
    run_sync(
        navidrome=NavidromeClient(
            base_url=os.getenv("NAVIDROME_URL", "http://localhost:4533"),
            user=os.getenv("NAVIDROME_USER", "admin"),
            password=os.getenv("NAVIDROME_PASSWORD", ""),
            public_url=os.getenv("NAVIDROME_PUBLIC_URL", "https://navi.sp-core.vip"),
        ),
        telegram=TelegramSender(
            bot_token=os.getenv("TELEGRAM_BOT_TOKEN", ""),
            chat_id=os.getenv("TELEGRAM_CHAT_ID", ""),
            thread_id=os.getenv("TELEGRAM_THREAD_ID") or None,
            quote_style=os.getenv("TELEGRAM_QUOTE_STYLE", "blockquote"),
        ),
        state_tracker=StateTracker(script_dir / ".state.json"),
        target_names=target_names,
        fallback_to_track=os.getenv("FALLBACK_TO_TRACK", "true").lower() in ("true", "1", "yes"),
        enricher=ListenBrainzEnricher(
            username=os.getenv("LISTENBRAINZ_USERNAME", ""),
            token=os.getenv("LISTENBRAINZ_TOKEN", ""),
        ),
        batch_size=int(os.getenv("MAX_ALBUMS_PER_SYNC", "20")),
    )
    _emit("result", ok=True, task="sync")


def run_update_from_stdin(script_dir: Path):
    from handlers import DiscographyHandler, DiscoveryHandler, SyncHandler, SystemHandler
    from modules.discoverer import YouTubeMusicDiscoverer
    from modules.downloader import MusicDownloader
    from modules.enricher import ListenBrainzEnricher
    from modules.navidrome import NavidromeClient
    from modules.resolver import UniversalResolver
    from modules.state import StateTracker
    from modules.telegram import TelegramBotListener, TelegramSender

    update = json.load(sys.stdin)

    nav_url = os.getenv("NAVIDROME_URL", "http://localhost:4533")
    nav_user = os.getenv("NAVIDROME_USER", "admin")
    nav_pass = os.getenv("NAVIDROME_PASSWORD", "")
    nav_public = os.getenv("NAVIDROME_PUBLIC_URL", "https://navi.sp-core.vip")
    tg_token = os.getenv("TELEGRAM_BOT_TOKEN", "")
    tg_chat = os.getenv("TELEGRAM_CHAT_ID", "")
    tg_thread = os.getenv("TELEGRAM_THREAD_ID") or None
    tg_style = os.getenv("TELEGRAM_QUOTE_STYLE", "blockquote")
    raw_names = os.getenv("PLAYLIST_NAMES", "Daily Jams,daily-jams,Discover Weekly")
    target_names_ordered = [n.strip() for n in raw_names.split(",") if n.strip()]
    target_names = set(target_names_ordered)
    fallback_to_track = os.getenv("FALLBACK_TO_TRACK", "true").lower() in ("true", "1", "yes")
    daemon_interval = int(os.getenv("DAEMON_INTERVAL_MINUTES", "30"))
    default_max_albums = int(os.getenv("MAX_ALBUMS_PER_SYNC", "20"))
    download_dir = os.getenv("DOWNLOAD_MUSIC_DIR", "/var/tmp/music_downloads")
    library_dir = os.getenv("LIBRARY_MUSIC_DIR", "/media/music")

    state_tracker = StateTracker(script_dir / ".state.json")
    navidrome = NavidromeClient(base_url=nav_url, user=nav_user, password=nav_pass, public_url=nav_public)
    enricher = ListenBrainzEnricher(
        username=os.getenv("LISTENBRAINZ_USERNAME", ""),
        token=os.getenv("LISTENBRAINZ_TOKEN", ""),
    )
    telegram = TelegramSender(bot_token=tg_token, chat_id=tg_chat, thread_id=tg_thread, quote_style=tg_style)
    universal_resolver = UniversalResolver()
    downloader = MusicDownloader(
        download_dir=download_dir,
        library_dir=library_dir,
        uid=int(os.getenv("DOWNLOAD_UID", "1000")),
        gid=int(os.getenv("DOWNLOAD_GID", "1000")),
        cookies_list=_discover_cookies(script_dir, download_dir),
        state_tracker=state_tracker,
    )

    discovery_cookie = os.getenv("DISCOVERY_COOKIES_PATH", "").strip() or None
    if not discovery_cookie or not os.path.isfile(discovery_cookie):
        cand = script_dir / "discovery_cookies.txt"
        if cand.is_file():
            discovery_cookie = str(cand)
    discoverer = YouTubeMusicDiscoverer(cookie_file=discovery_cookie, music_dir=library_dir)

    class _EnqueueBridge:
        def __init__(self):
            self.downloader = downloader
            self.enqueued_count = 0
            self.paused = False

        def is_album_in_queue(self, album_name: str, artist_name: str) -> bool:
            return False

        def enqueue(self, job) -> int:
            self.enqueued_count += 1
            _emit("enqueue", job=asdict(job))
            return self.enqueued_count

        def get_status(self) -> dict:
            return {"paused": False, "active_details": "", "pending_count": self.enqueued_count}

    queue_bridge = _EnqueueBridge()

    disc_handler = DiscographyHandler(
        download_queue=queue_bridge,
        universal_resolver=universal_resolver,
        navidrome=navidrome,
        state_tracker=state_tracker,
        enricher=enricher,
        target_names_ordered=target_names_ordered,
        default_max_albums=default_max_albums,
        fallback_to_track=fallback_to_track,
        session_cache_file=script_dir / ".disc_sessions.json",
    )
    sync_handler = SyncHandler(
        navidrome=navidrome,
        state_tracker=state_tracker,
        target_names=target_names,
        default_max_albums=default_max_albums,
        fallback_to_track=fallback_to_track,
        enricher=enricher,
        tg_token=tg_token,
        tg_style=tg_style,
    )
    discovery_handler = DiscoveryHandler(
        discoverer=discoverer,
        navidrome=navidrome,
        state_tracker=state_tracker,
        download_queue=queue_bridge,
    )
    system_handler = SystemHandler(
        state_tracker=state_tracker,
        download_queue=queue_bridge,
        navidrome=navidrome,
        discoverer=discoverer,
        target_names=target_names,
        default_max_albums=default_max_albums,
        daemon_interval=daemon_interval,
        nav_url=nav_url,
        download_music_dir=download_dir,
        library_music_dir=library_dir,
        resolver=universal_resolver,
    )

    authorized_chats = [t.chat_id for t in telegram.targets]
    listener = TelegramBotListener(
        bot_token=tg_token,
        authorized_chat_ids=authorized_chats,
        on_sync_command=sync_handler.on_sync_command,
        on_status_command=system_handler.on_status_command,
        on_limit_command=system_handler.on_limit_command,
        on_limit_incompletos_command=system_handler.on_limit_incompletos_command,
        on_download_command=disc_handler.on_download_command,
        on_add_command=disc_handler.on_add_command,
        on_discover_command=discovery_handler.on_discover_command,
        on_new_releases_command=discovery_handler.on_new_releases_command,
        on_download_rec_command=discovery_handler.on_download_rec_command,
        on_download_nov_command=discovery_handler.on_download_nov_command,
        on_add_disc_callback=disc_handler.on_add_disc_callback,
        on_retry_failed_callback=disc_handler.on_retry_failed_callback,
        on_discard_command=system_handler.on_discard_command,
        on_restore_command=system_handler.on_restore_command,
        on_injected_command=sync_handler.on_injected_command,
        on_incompletos_command=system_handler.on_incompletos_command,
        on_unificar_command=system_handler.on_unificar_command,
        on_noche_command=system_handler.on_noche_command,
        on_fallidos_command=system_handler.on_fallidos_command,
        on_reintentar_fallidos_command=system_handler.on_reintentar_fallidos_command,
        on_completar_command=system_handler.on_completar_command,
        on_download_incomplete_batch_callback=system_handler.on_download_incomplete_batch_callback,
        state_tracker=state_tracker,
    )
    disc_handler.set_listener(listener)
    sync_handler.set_listener(listener)
    discovery_handler.set_listener(listener)
    system_handler.set_listener(listener)
    listener.download_worker = queue_bridge

    listener.handle_update(update)
    for t in list(threading.enumerate()):
        if t is not threading.main_thread() and t.is_alive():
            t.join(timeout=180.0)
    _emit("result", ok=True, enqueued=queue_bridge.enqueued_count)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", default=None)
    parser.add_argument("--job-stdin", action="store_true")
    parser.add_argument("--sync", action="store_true")
    parser.add_argument("--update-stdin", action="store_true")
    args = parser.parse_args()

    script_dir = Path(__file__).resolve().parent
    env_path = Path(args.config) if args.config else (script_dir / ".env")
    if env_path.exists():
        load_dotenv(dotenv_path=env_path)
    else:
        load_dotenv()

    if args.job_stdin:
        run_job_from_stdin(script_dir)
    elif args.sync:
        run_sync_once(script_dir)
    elif args.update_stdin:
        run_update_from_stdin(script_dir)
    else:
        parser.print_help()


if __name__ == "__main__":
    main()
