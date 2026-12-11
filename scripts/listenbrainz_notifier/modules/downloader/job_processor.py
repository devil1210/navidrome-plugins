#!/usr/bin/env python3
"""
Job processor for sequential download jobs (albums, tracks, playlists).
"""

import gc
import logging
import os
import re
import time
import uuid
from dataclasses import asdict
from pathlib import Path
from typing import Any, Dict, List, Optional

from ..models import DownloadJob, ResolvedAlbum, ResolvedTrack
from ..syncer import titles_match
from .batch_view import build_batch_progress_rich_html
from .streamer import AlbumProgressStreamer

logger = logging.getLogger("listenbrainz_notifier")


def _mark_album_audited_complete(queue: Any, album: Any, job: Optional[DownloadJob] = None):
    """Marks both the resolved album name and any original candidate album name as audited complete."""
    if not getattr(queue, "state_tracker", None):
        return
    try:
        queue.state_tracker.mark_audited_complete(album.album_name, album.artist_name)
        orig_name = getattr(album, "original_album_name", None)
        if orig_name and orig_name != album.album_name:
            queue.state_tracker.mark_audited_complete(orig_name, album.artist_name)
        if job and "Nocturno:" in (job.title or ""):
            try:
                orig_part = job.title.split("Nocturno:", 1)[1].strip()
                if " — " in orig_part:
                    o_art, o_alb = orig_part.split(" — ", 1)
                    queue.state_tracker.mark_audited_complete(o_alb.strip(), o_art.strip())
            except Exception:
                pass
    except Exception as e:
        logger.debug("Error marcando álbum completo en state_tracker: %s", e)


_BLOCK_KEYWORDS = (
    "bloqueo temporal",
    "bot",
    "sign in",
    "confirm your age",
    "confirm you’re not a bot",
    "confirm you're not a bot",
    "video unavailable",
    "rate-limited",
    "http error 403",
    "cookies",
)


def _handle_album_failure(
    queue: Any,
    album: ResolvedAlbum,
    job: DownloadJob,
    err: Any,
    chat_id: str,
    descargas_thread_id: Optional[str],
    idx: int,
    total_albums: int,
    is_single_release: bool,
    item_type: str,
    batch_items: List[Dict[str, Any]],
    update_batch_cb: Any,
) -> bool:
    """Records failure, updates Circuit Breaker, and returns True if queue should pause/break."""
    if getattr(queue, "state_tracker", None):
        queue.state_tracker.record_failed_item(
            name=album.album_name,
            artist=album.artist_name,
            url=album.url,
            reason=str(err),
        )
        orig_name = getattr(album, "original_album_name", None)
        if orig_name and orig_name != album.album_name:
            queue.state_tracker.record_failed_item(
                name=orig_name,
                artist=album.artist_name,
                url=album.url,
                reason=str(err),
            )
        if "Nocturno:" in (job.title or ""):
            try:
                orig_part = job.title.split("Nocturno:", 1)[1].strip()
                if " — " in orig_part:
                    o_art, o_alb = orig_part.split(" — ", 1)
                    queue.state_tracker.record_failed_item(
                        name=o_alb.strip(),
                        artist=o_art.strip(),
                        url=album.url,
                        reason=str(err),
                    )
            except Exception as ex:
                logger.debug("Error parsing Nocturno title for failure tracking: %s", ex)

    err_str = str(err).lower()
    if any(w in err_str for w in _BLOCK_KEYWORDS):
        queue.consecutive_block_errors += 1
    else:
        queue.consecutive_block_errors = 0

    logger.error("Error descargando %s '%s': %s", item_type.lower(), album.album_name, err)
    if not is_single_release and idx <= len(batch_items):
        batch_items[idx - 1]["status"] = "failed"
        update_batch_cb(batch_items[idx - 1]["name"])
        queue._send_reply(
            chat_id,
            f"⚠️ <b>[{idx}/{total_albums}] Error descargando {item_type.lower()}:</b>\n"
            f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
            f"• <i>{err}</i>",
            descargas_thread_id,
        )

    if queue.consecutive_block_errors >= 3:
        logger.warning("Circuit breaker activado: 3 fallos consecutivos por posible bloqueo/cookies de YouTube. Pausando cola.")
        with queue.lock:
            if job.albums and job.albums[0] is album:
                job.albums.pop(0)
            queue.paused = True
            qsize = queue.queue.qsize() + len(job.albums)
            queue._save_queue_state()
        queue._send_reply(
            chat_id,
            f"🛑 <b>Cola pausada por protección (Circuit Breaker):</b>\n"
            f"• Se detectaron <b>3 fallos consecutivos</b> por bloqueo, restricción de edad o cookies expiradas en YouTube.\n"
            f"• Se <b>pausó la cola automáticamente</b> manteniendo las tareas pendientes ({qsize} en espera).\n"
            f"💡 <i>Renueva las cookies o espera unos minutos, luego usa <code>/reanudar</code> o la WebApp para continuar.</i>",
            descargas_thread_id,
        )
        return True
    return False


def process_download_job(queue: Any, job: DownloadJob):
    """Executes a single DownloadJob sequentially, tracking progress and updating batch status."""
    chat_id = job.chat_id
    if not chat_id and queue.listener and getattr(queue.listener, "authorized_chat_ids", None):
        auth_c = getattr(queue.listener, "authorized_chat_ids")
        chat_id = list(auth_c)[0] if auth_c else ""
    elif not chat_id and queue.telegram_sender and getattr(queue.telegram_sender, "targets", None):
        chat_id = queue.telegram_sender.targets[0].chat_id
    elif not chat_id:
        chat_id = os.getenv("TELEGRAM_CHAT_ID", "").split(",")[0].strip()

    descargas_thread_id = (
        queue._resolve_topic_thread_id(
            chat_id, "descargas", "📥 Descargas", icon_color=7322096, caller_thread_id=job.thread_id
        )
        or job.thread_id
        or os.getenv("TELEGRAM_TOPIC_DESCARGAS_ID", None)
    )
    anadidos_thread_id = (
        queue._resolve_topic_thread_id(
            chat_id, "anadidos", "✨ Añadidos", icon_color=9367192, caller_thread_id=job.thread_id
        )
        or descargas_thread_id
        or job.thread_id
    )

    original_albums = list(job.albums)
    original_tracks = list(job.tracks)
    total_albums = len(original_albums)
    total_tracks = len(original_tracks)
    is_incompletes_batch = "Incompletos" in (job.source_desc or "") or "Lote" in (job.title or "")
    is_single_release = not is_incompletes_batch and ((total_albums == 1 and total_tracks == 0) or (total_albums == 0 and total_tracks == 1))

    batch_items: List[Dict[str, Any]] = []
    if not is_single_release:
        for b_idx, a in enumerate(original_albums, 1):
            itype = "Sencillo" if getattr(a, "is_single", False) else "Álbum"
            batch_items.append({"index": b_idx, "type": itype, "name": f"{a.artist_name} — {a.album_name}", "status": "pending"})
        for t_idx, trk in enumerate(original_tracks, total_albums + 1):
            batch_items.append({"index": t_idx, "type": "Pista", "name": f"{trk.artist} — {trk.title}", "status": "pending"})

    batch_msg_id = None
    if not is_single_release and len(batch_items) > 1:
        init_html = queue._build_batch_progress_rich_html(
            title=job.title,
            items=batch_items,
            completed_count=0,
            total_count=len(batch_items),
            current_item_name=batch_items[0]["name"] if batch_items else "",
            dest_folder=queue.win_dest,
            finished=False,
        )
        if job.status_msg_id and queue.listener:
            queue.listener.edit_message_text(
                chat_id=chat_id,
                message_id=job.status_msg_id,
                text="📦 <b>Iniciando descarga por lote...</b>",
                rich_message={"html": init_html},
            )
            batch_msg_id = job.status_msg_id
        elif queue.listener:
            batch_msg_id = queue.listener.send_reply(
                chat_id,
                "📦 <b>Iniciando descarga por lote...</b>",
                descargas_thread_id,
                rich_message={"html": init_html},
            )

    def _update_batch_progress(curr_name: str = "", finished: bool = False, reply_markup: Optional[Dict[str, Any]] = None):
        if not batch_msg_id or not queue.listener:
            return
        done_cnt = sum(1 for it in batch_items if it.get("status") in ("done", "skipped", "failed"))
        b_html = queue._build_batch_progress_rich_html(
            title=job.title,
            items=batch_items,
            completed_count=done_cnt,
            total_count=len(batch_items),
            current_item_name=curr_name,
            dest_folder=queue.win_dest,
            finished=finished,
        )
        failed_in_batch = sum(1 for it in batch_items if it.get("status") == "failed")
        if finished:
            hdr_text = f"⚠️ <b>¡Lote finalizado con {failed_in_batch} error{'es' if failed_in_batch > 1 else ''}!</b>" if failed_in_batch > 0 else "✅ <b>¡Lote finalizado con éxito!</b>"
        else:
            hdr_text = "📦 <b>Progreso de Descarga por Lote</b>"

        try:
            queue.listener.edit_message_text(
                chat_id=chat_id,
                message_id=batch_msg_id,
                text=hdr_text,
                reply_markup=reply_markup,
                rich_message={"html": b_html},
            )
        except Exception as be:
            logger.debug("Error updating batch progress card: %s", be)

    if not is_single_release and not batch_msg_id:
        if len(queue.downloader.cookies_list) > 1:
            cookies_status = f"🍪 <b>Rotación activa:</b> {len(queue.downloader.cookies_list)} cuentas alternándose."
        elif len(queue.downloader.cookies_list) == 1:
            cookies_status = f"🍪 <b>Cookies activas:</b> 1 cuenta conectada (<code>{queue.downloader.cookies_list[0].name}</code>)."
        else:
            cookies_status = "⚡ <i>Descarga estándar activa (aceleración multi-hilo y JS V8).</i>"

        queue._send_reply(
            chat_id,
            f"⬇️ <b>Iniciando descarga directa al servidor</b>\n\n"
            f"• <b>Tarea:</b> {job.title}\n"
            f"• <b>Álbumes / Sencillos:</b> {total_albums}\n"
            f"• <b>Canciones sueltas:</b> {total_tracks}\n"
            f"• <b>Destino:</b> <code>{queue.win_dest}</code>\n"
            f"• <b>Formato:</b> M4A HD (carátulas <code>cover.jpg</code> e incrustación nativa)\n"
            f"• {cookies_status}",
            descargas_thread_id,
        )

    ok_count = 0
    skipped_count = 0
    failed_count = 0
    needs_navidrome_scan = False
    failed_albums: List[ResolvedAlbum] = []
    failed_tracks: List[ResolvedTrack] = []

    idx = 0
    prev_album = None
    while True:
        if prev_album is not None and not queue.cancel_requested and queue.running:
            with queue.lock:
                if queue.current_job and queue.current_job.albums and queue.current_job.albums[0] is prev_album:
                    queue.current_job.albums.pop(0)
                queue._save_queue_state()
            prev_album = None

        while queue.paused and not queue.cancel_requested and queue.running:
            time.sleep(1.0)

        if queue.cancel_requested:
            logger.info("Cancelación de descarga solicitada para '%s'. Abortando cola.", job.title)
            queue._send_reply(
                chat_id,
                f"🛑 <b>Descarga cancelada a petición del usuario.</b>\n"
                f"• <b>Tarea:</b> {job.title}\n"
                f"• <b>Álbumes procesados antes de cancelar:</b> {idx}/{total_albums}",
                descargas_thread_id,
            )
            break
        if not queue.running:
            break

        with queue.lock:
            if not job.albums:
                break
            album = job.albums[0]
            prev_album = album
            idx += 1
            official_tracks: List[Dict[str, Any]] = []
            total_rem = len(job.albums)
            queue.active_details = f"[{idx}/{idx + total_rem - 1}] {album.artist_name} - {album.album_name}"

        if not is_single_release and idx <= len(batch_items):
            batch_items[idx - 1]["status"] = "downloading"
            _update_batch_progress(batch_items[idx - 1]["name"])

        item_type = "Sencillo" if getattr(album, "is_single", False) else "Álbum"
        folder_name = queue.downloader.sanitize_name(album.album_name)
        target_folder = queue.downloader.download_dir / folder_name

        # 1. Check Navidrome library
        existing_album = None
        if queue.navidrome:
            try:
                existing_album = queue.navidrome.find_album_match(album.album_name, album.artist_name, strict_artist=True)
                if existing_album:
                    ex_name = existing_album.get("name") or existing_album.get("title") or ""
                    def _norm_title(s: str) -> str:
                        s_clean = re.sub(r"\s*[\(\[].*?[\)\]]", "", s or "").strip()
                        s_clean = re.sub(r"\s*-\s*(deluxe|expanded|anniversary|remastered|bonus track|edition|version).*", "", s_clean, flags=re.I).strip()
                        return re.sub(r"[^\w\s]", "", s_clean.lower()).strip()
                    if ex_name and _norm_title(ex_name) != _norm_title(album.album_name):
                        logger.warning(
                            "Descartando coincidencia aproximada de Navidrome: '%s' no es idéntico a '%s'",
                            ex_name, album.album_name
                        )
                        existing_album = None
            except Exception as ex:
                logger.warning("Error comprobando álbum en Navidrome: %s", ex)

        disk_audio_files = []
        if target_folder.is_dir():
            disk_audio_files = [
                f for f in target_folder.iterdir()
                if f.is_file() and f.suffix.lower() in ('.m4a', '.mp3', '.opus', '.webm', '.flac')
            ]

        if existing_album:
            nav_tracks = []
            try:
                nav_tracks = queue.navidrome.get_album_tracks(existing_album["id"])
            except Exception as ex:
                logger.warning("Error obteniendo pistas de Navidrome para álbum '%s': %s", album.album_name, ex)

            official_tracks = []
            try:
                official_tracks = queue.downloader.get_album_tracklist(album)
            except Exception as ex:
                logger.warning("Error obteniendo tracklist oficial para '%s': %s", album.album_name, ex)
            if not official_tracks:
                official_tracks = getattr(album, "tracks", []) or []
            if not official_tracks and getattr(album, "album_name", None):
                official_tracks = [{"index": 1, "title": album.album_name, "id": ""}]

            if official_tracks:
                nav_titles = [t.get("title", "") for t in nav_tracks]
                disk_names = [f.stem for f in disk_audio_files]

                missing_indices = []
                for t_idx, trk in enumerate(official_tracks, 1):
                    track_name = trk.get("title", "") if isinstance(trk, dict) else str(trk)
                    idx_val = trk.get("index", t_idx) if isinstance(trk, dict) else t_idx
                    found_in_nav = any(titles_match(track_name, nt) for nt in nav_titles)
                    found_on_disk = any(titles_match(track_name, dn) for dn in disk_names)
                    if not found_in_nav and not found_on_disk:
                        missing_indices.append(idx_val)

                present_count = len(official_tracks) - len(missing_indices)
                if getattr(job, "is_secondary", False) and present_count >= 8 and len(missing_indices) <= 2:
                    logger.info(
                        "⏭️ [Cola Secundaria] '%s' prácticamente completo (%d/%d pistas). Omitiendo para evitar duplicados.",
                        album.album_name, present_count, len(official_tracks)
                    )
                    skipped_count += 1
                    _mark_album_audited_complete(queue, album, job)
                    continue
                if len(missing_indices) == 0:
                    logger.info(
                        "El %s '%s' ya está completo en Navidrome/disco (%d/%d pistas). Omitiendo.",
                        item_type.lower(), album.album_name, present_count, len(official_tracks)
                    )
                    skipped_count += 1
                    _mark_album_audited_complete(queue, album, job)
                    resolved_titles = [trk.get("title", "") if isinstance(trk, dict) else str(trk) for trk in official_tracks]
                    queue._clean_playlist_for_resolved_items(job, resolved_titles=resolved_titles, album_name=album.album_name)
                    if not is_single_release and idx <= len(batch_items):
                        batch_items[idx - 1]["status"] = "skipped"
                        _update_batch_progress(batch_items[idx - 1]["name"])
                        queue._send_reply(
                            chat_id,
                            f"💿 <b>[{idx}/{total_albums}] {item_type} ya completo en tu biblioteca:</b>\n"
                            f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                            f"✨ <i>Verificadas {present_count}/{len(official_tracks)} pistas. Omitida la re-descarga.</i>",
                            descargas_thread_id,
                        )
                    elif is_single_release and job.status_msg_id and queue.listener:
                        queue.listener.edit_message_text(
                            chat_id,
                            job.status_msg_id,
                            f"💿 <b>{album.artist_name} — {album.album_name}</b> ya está completo en tu biblioteca ({present_count} pistas).",
                        )
                    continue
                elif present_count > 0:
                    logger.info(
                        "El %s '%s' está parcial en Navidrome (%d/%d pistas). Descargando %d pistas faltantes...",
                        item_type.lower(), album.album_name, present_count, len(official_tracks), len(missing_indices)
                    )
                    missing_preview = ", ".join(f"#{i}" for i in missing_indices[:10])
                    if len(missing_indices) > 10:
                        missing_preview += f" y {len(missing_indices) - 10} más"

                    init_msg_id = None
                    if not (is_single_release and job.status_msg_id):
                        init_msg_id = queue._send_reply(
                            chat_id,
                            f"💿 <b>[{idx}/{total_albums}] {item_type} parcial en biblioteca:</b>\n"
                            f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                            f"✨ <i>Detectadas {present_count}/{len(official_tracks)} pistas en Navidrome.</i>\n"
                            f"📥 <b>Descargando {len(missing_indices)} pistas faltantes:</b>\n"
                            f"• <i>{missing_preview}</i>\n"
                            f"• <b>Destino:</b> <code>{queue.win_dest}\\{folder_name}</code>",
                            descargas_thread_id,
                        )

                    streamer = AlbumProgressStreamer(
                        queue=queue,
                        chat_id=chat_id,
                        thread_id=descargas_thread_id,
                        album=album,
                        tracks=official_tracks,
                        dest_folder=f"{queue.win_dest}\\{folder_name}",
                        missing_indices=set(missing_indices),
                        initial_msg_id=(job.status_msg_id if is_single_release else init_msg_id),
                    )
                    streamer.start()
                    queue.downloader.progress_callback = streamer.handle_progress
                    ok = False
                    err = "Error desconocido"
                    try:
                        ok, err = queue.downloader.download_album_tracks(album, missing_indices)
                    except Exception as exc:
                        logger.error("Excepción al descargar pistas de '%s': %s", album.album_name, exc, exc_info=True)
                        err = f"Fallo de descarga/disco: {exc}"
                    finally:
                        queue.downloader.progress_callback = None
                        streamer.finish(success=ok, final_note=str(err) if not ok else "")

                    if ok:
                        ok_count += 1
                        queue.consecutive_block_errors = 0
                        _mark_album_audited_complete(queue, album, job)
                        resolved_titles = [trk.get("title", "") if isinstance(trk, dict) else str(trk) for trk in getattr(album, "tracks", [])]
                        queue._clean_playlist_for_resolved_items(job, resolved_titles=resolved_titles, album_name=album.album_name)
                        actual_folder = Path(err) if (err and Path(err).is_dir()) else target_folder
                        queue._send_album_rich_notification(chat_id, anadidos_thread_id, album, actual_folder)
                        if not is_single_release and idx <= len(batch_items):
                            batch_items[idx - 1]["status"] = "done"
                            _update_batch_progress(batch_items[idx - 1]["name"])
                        if not getattr(queue, "bot_token", None):
                            queue._send_reply(
                                chat_id,
                                f"📥 <b>[{idx}/{total_albums}] Pistas faltantes descargadas con éxito:</b>\n"
                                f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                                f"• Descargadas <b>{len(missing_indices)}</b> pistas faltantes.",
                                descargas_thread_id,
                            )
                    else:
                        failed_count += 1
                        failed_albums.append(album)
                        if _handle_album_failure(
                            queue, album, job, err, chat_id, descargas_thread_id,
                            idx, total_albums, is_single_release, item_type, batch_items, _update_batch_progress
                        ):
                            break
                    continue
            else:
                nav_cnt = len(nav_tracks)
                is_single = getattr(album, "is_single", False) or is_single_release
                track_numbers = [t.get("track") for t in nav_tracks if t.get("track") and isinstance(t.get("track"), int)]
                max_trkn = max(track_numbers) if track_numbers else nav_cnt
                has_missing_gaps = False
                if track_numbers and len(track_numbers) >= 2:
                    expected_set = set(range(min(track_numbers), max(track_numbers) + 1))
                    if len(expected_set) > len(track_numbers):
                        has_missing_gaps = True

                if is_single or (nav_cnt >= 8 and max_trkn <= nav_cnt and not has_missing_gaps):
                    logger.info("El %s '%s' de '%s' ya existe completo en Navidrome (ID: %s, %d pistas). Omitiendo.", item_type.lower(), album.album_name, album.artist_name, existing_album.get("id"), nav_cnt)
                    skipped_count += 1
                    _mark_album_audited_complete(queue, album, job)
                    resolved_titles = [trk.get("title", "") if isinstance(trk, dict) else str(trk) for trk in getattr(album, "tracks", [])]
                    queue._clean_playlist_for_resolved_items(job, resolved_titles=resolved_titles, album_name=album.album_name)
                    if not is_single_release and idx <= len(batch_items):
                        batch_items[idx - 1]["status"] = "skipped"
                        _update_batch_progress(batch_items[idx - 1]["name"])
                        queue._send_reply(
                            chat_id,
                            f"💿 <b>[{idx}/{total_albums}] {item_type} ya en tu biblioteca:</b>\n"
                            f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                            f"✨ <i>Ya existe en tu colección de Navidrome ({nav_cnt} pistas). Se omitió la re-descarga.</i>",
                            descargas_thread_id,
                        )
                    elif is_single_release and job.status_msg_id and queue.listener:
                        queue.listener.edit_message_text(
                            chat_id,
                            job.status_msg_id,
                            f"💿 <b>{album.artist_name} — {album.album_name}</b> ya existe en tu colección de Navidrome ({nav_cnt} pistas).",
                        )
                    continue
                else:
                    logger.info("El álbum '%s' tiene %d pista(s) en Navidrome pero faltan pistas (max: %d, gaps: %s). Procediendo a descargar para completarlo.", album.album_name, nav_cnt, max_trkn, has_missing_gaps)

        # 2. Check local disk integrity
        is_single = getattr(album, "is_single", False) or is_single_release
        already_on_disk = False
        disk_path_str = f"{queue.win_dest}\\{folder_name}"
        track_count = 0
        existing_disk_folder = None

        if target_folder.is_dir():
            existing_disk_folder = target_folder

        if not existing_disk_folder and queue.downloader.library_dir:
            clean_target_album = queue.downloader.sanitize_name(album.album_name).lower()
            clean_target_artist = queue.downloader.sanitize_name(album.artist_name)
            def _norm_folder(s: str) -> str:
                s = re.sub(r"^\[\d{4}\]\s*-\s*", "", s or "").strip().lower()
                s = re.sub(r"[\"'“”‘’`_]", " ", s)
                s = re.sub(r"[^\w\s]", " ", s)
                return " ".join(s.split())

            norm_target_album = _norm_folder(clean_target_album)
            candidate_categories = ["General", "J-Music", "Compilaciones", "Soundtracks/Worldwide", "Soundtracks/J-Music", ""]
            for cat in candidate_categories:
                cat_dir = (queue.downloader.library_dir / cat) if cat else queue.downloader.library_dir
                if not cat_dir.is_dir():
                    continue
                artist_dir = cat_dir / clean_target_artist
                if artist_dir.is_dir():
                    for sub in artist_dir.iterdir():
                        if sub.is_dir():
                            sub_clean = re.sub(r"^\[\d{4}\]\s*-\s*", "", sub.name).strip().lower()
                            if sub_clean == clean_target_album or sub.name.lower() == clean_target_album or (norm_target_album and _norm_folder(sub.name) == norm_target_album):
                                existing_disk_folder = sub
                                cat_win = f"\\{cat}" if cat else ""
                                disk_path_str = f"{queue.win_dest}{cat_win}\\{artist_dir.name}\\{sub.name}".replace("/", "\\")
                                break
                if existing_disk_folder:
                    break

        if existing_disk_folder:
            is_valid, track_count, status_msg = queue.downloader.verify_album_integrity(existing_disk_folder)
            if getattr(job, "is_secondary", False) and track_count >= 8:
                logger.info("⏭️ [Cola Secundaria] '%s' ya tiene %d pistas en disco (%s). Omitiendo.", album.album_name, track_count, existing_disk_folder.name)
                skipped_count += 1
                _mark_album_audited_complete(queue, album, job)
                continue

            disk_files = [
                f for f in existing_disk_folder.iterdir()
                if f.is_file() and f.suffix.lower() in ('.m4a', '.mp3', '.opus', '.webm', '.flac')
            ]
            disk_track_nums = []
            for df in disk_files:
                m_num = re.match(r"^(\d{1,3})\s*[\.\-_]", df.name)
                if m_num:
                    disk_track_nums.append(int(m_num.group(1)))

            disk_has_gaps = False
            if disk_track_nums and len(disk_track_nums) >= 2:
                if min(disk_track_nums) > 1 or len(set(range(min(disk_track_nums), max(disk_track_nums) + 1))) > len(disk_track_nums):
                    disk_has_gaps = True
            elif disk_track_nums and len(disk_track_nums) == 1 and disk_track_nums[0] > 1:
                disk_has_gaps = True

            official_tracks_disk = []
            try:
                official_tracks_disk = queue.downloader.get_album_tracklist(album)
            except Exception:
                official_tracks_disk = []
            if not official_tracks_disk:
                official_tracks_disk = getattr(album, "tracks", []) or []
            if not official_tracks_disk and getattr(album, "album_name", None):
                official_tracks_disk = [{"index": 1, "title": album.album_name, "id": ""}]

            if official_tracks_disk:
                missing_disk_indices = []
                for t_idx, trk in enumerate(official_tracks_disk, 1):
                    track_name = trk.get("title", "") if isinstance(trk, dict) else str(trk)
                    idx_val = trk.get("index", t_idx) if isinstance(trk, dict) else t_idx
                    found_df = False
                    for df in disk_files:
                        m_num = re.match(r"^(\d{1,3})\s*[\.\-_]", df.name)
                        if m_num and int(m_num.group(1)) == idx_val:
                            found_df = True
                            break
                        if titles_match(track_name, df.stem):
                            found_df = True
                            break
                    if not found_df:
                        missing_disk_indices.append(idx_val)

                if len(missing_disk_indices) == 0 and is_valid and len(disk_files) > 0:
                    already_on_disk = True
                elif len(disk_files) > 0 and len(missing_disk_indices) < len(official_tracks_disk):
                    logger.info(
                        "El %s '%s' está parcial en disco (%d/%d pistas). Descargando %d pistas faltantes...",
                        item_type.lower(), album.album_name, len(official_tracks_disk) - len(missing_disk_indices), len(official_tracks_disk), len(missing_disk_indices)
                    )
                    missing_preview = ", ".join(f"#{i}" for i in missing_disk_indices[:10])
                    if len(missing_disk_indices) > 10:
                        missing_preview += f" y {len(missing_disk_indices) - 10} más"

                    init_msg_id = None
                    if not (is_single_release and job.status_msg_id):
                        init_msg_id = queue._send_reply(
                            chat_id,
                            f"📁 <b>[{idx}/{total_albums}] {item_type} parcial en disco:</b>\n"
                            f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                            f"📥 <b>Descargando {len(missing_disk_indices)} pistas faltantes:</b>\n"
                            f"• <i>{missing_preview}</i>\n"
                            f"• <b>Carpeta:</b> <code>{disk_path_str}</code>",
                            descargas_thread_id,
                        )

                    streamer = AlbumProgressStreamer(
                        queue=queue,
                        chat_id=chat_id,
                        thread_id=descargas_thread_id,
                        album=album,
                        tracks=official_tracks_disk,
                        dest_folder=f"{queue.win_dest}\\{folder_name}",
                        missing_indices=set(missing_disk_indices),
                        initial_msg_id=(job.status_msg_id if is_single_release else init_msg_id),
                    )
                    streamer.start()
                    queue.downloader.progress_callback = streamer.handle_progress
                    ok = False
                    err = "Error desconocido"
                    try:
                        ok, err = queue.downloader.download_album_tracks(album, missing_disk_indices)
                    except Exception as exc:
                        logger.error("Excepción al descargar pistas de '%s': %s", album.album_name, exc, exc_info=True)
                        err = f"Fallo de descarga/disco: {exc}"
                    finally:
                        queue.downloader.progress_callback = None
                        streamer.finish(success=ok, final_note=str(err) if not ok else "")

                    if ok:
                        ok_count += 1
                        queue.consecutive_block_errors = 0
                        _mark_album_audited_complete(queue, album, job)
                        resolved_titles = [trk.get("title", "") if isinstance(trk, dict) else str(trk) for trk in getattr(album, "tracks", [])]
                        queue._clean_playlist_for_resolved_items(job, resolved_titles=resolved_titles, album_name=album.album_name)
                        actual_folder = Path(err) if (err and Path(err).is_dir()) else existing_disk_folder
                        queue._send_album_rich_notification(chat_id, anadidos_thread_id, album, actual_folder)
                        if not is_single_release and idx <= len(batch_items):
                            batch_items[idx - 1]["status"] = "done"
                            _update_batch_progress(batch_items[idx - 1]["name"])
                        if not getattr(queue, "bot_token", None):
                            queue._send_reply(
                                chat_id,
                                f"📥 <b>[{idx}/{total_albums}] Pistas faltantes descargadas con éxito:</b>\n"
                                f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                                f"• Descargadas <b>{len(missing_disk_indices)}</b> pistas faltantes.",
                                descargas_thread_id,
                            )
                    else:
                        failed_count += 1
                        failed_albums.append(album)
                        if _handle_album_failure(
                            queue, album, job, err, chat_id, descargas_thread_id,
                            idx, total_albums, is_single_release, item_type, batch_items, _update_batch_progress
                        ):
                            break
                    continue
            else:
                if is_valid and (is_single or (not disk_has_gaps and track_count >= 1)):
                    already_on_disk = True

        if already_on_disk:
            logger.info("El %s '%s' ya existe e íntegro en disco (%d pistas). Omitiendo.", item_type.lower(), album.album_name, track_count)
            skipped_count += 1
            needs_navidrome_scan = True
            _mark_album_audited_complete(queue, album, job)
            resolved_titles = [trk.get("title", "") if isinstance(trk, dict) else str(trk) for trk in getattr(album, "tracks", [])]
            queue._clean_playlist_for_resolved_items(job, resolved_titles=resolved_titles, album_name=album.album_name)
            if not is_single_release and idx <= len(batch_items):
                batch_items[idx - 1]["status"] = "skipped"
                _update_batch_progress(batch_items[idx - 1]["name"])
                queue._send_reply(
                    chat_id,
                    f"📁 <b>[{idx}/{total_albums}] {item_type} verificado en disco:</b>\n"
                    f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                    f"• <b>Carpeta:</b> <code>{disk_path_str}</code>\n"
                    f"✨ <i>Verificación de integridad exitosa ({track_count} pistas). Omitida la re-descarga.</i>",
                    descargas_thread_id,
                )
            elif is_single_release and job.status_msg_id and queue.listener:
                queue.listener.edit_message_text(
                    chat_id,
                    job.status_msg_id,
                    f"📁 <b>{album.artist_name} — {album.album_name}</b> verificado e íntegro en disco ({track_count} pistas).",
                )
            continue
        elif target_folder.is_dir():
            logger.info("La carpeta del %s '%s' existe pero incompleta (%s). Completando con yt-dlp...", item_type.lower(), album.album_name, status_msg)

        # 3. Real full download
        logger.info("Downloading %s %d/%d: '%s' by '%s'", item_type.lower(), idx, total_albums, album.album_name, album.artist_name)
        init_msg_id = None
        if not is_single_release:
            init_msg_id = queue._send_reply(
                chat_id,
                f"💿 <b>[{idx}/{total_albums}] Descargando {item_type.lower()}:</b>\n"
                f"• <b>{album.artist_name}</b> — <i>{album.album_name}</i>\n"
                f"• <b>Destino:</b> <code>{queue.win_dest}\\{folder_name}</code>",
                descargas_thread_id,
            )

        official_tracklist = []
        try:
            official_tracklist = queue.downloader.get_album_tracklist(album)
        except Exception:
            official_tracklist = []
        if not official_tracklist:
            official_tracklist = getattr(album, "tracks", []) or []
        if not official_tracklist and getattr(album, "album_name", None):
            official_tracklist = [{"index": 1, "title": album.album_name, "id": ""}]

        streamer = AlbumProgressStreamer(
            queue=queue,
            chat_id=chat_id,
            thread_id=descargas_thread_id,
            album=album,
            tracks=official_tracklist,
            dest_folder=f"{queue.win_dest}\\{folder_name}",
            initial_msg_id=(job.status_msg_id if is_single_release else init_msg_id),
        )
        streamer.start()
        queue.downloader.progress_callback = streamer.handle_progress
        success = False
        err = "Error desconocido"
        cached_official_titles = [t.get("title", "") for t in official_tracks if t.get("title")] if official_tracks else None
        try:
            if cached_official_titles:
                success, err = queue.downloader.download_album(album, official_tracklist=cached_official_titles)
            else:
                success, err = queue.downloader.download_album(album)
        except Exception as exc:
            logger.error("Excepción al descargar álbum '%s': %s", album.album_name, exc, exc_info=True)
            err = f"Fallo de descarga/disco: {exc}"
        finally:
            queue.downloader.progress_callback = None
            streamer.finish(success=success, final_note=str(err) if not success else "")

        if success:
            ok_count += 1
            queue.consecutive_block_errors = 0
            _mark_album_audited_complete(queue, album, job)
            resolved_titles = [trk.get("title", "") if isinstance(trk, dict) else str(trk) for trk in getattr(album, "tracks", [])]
            queue._clean_playlist_for_resolved_items(job, resolved_titles=resolved_titles, album_name=album.album_name)
            actual_folder = Path(err) if (err and Path(err).is_dir()) else target_folder
            queue._send_album_rich_notification(chat_id, anadidos_thread_id, album, actual_folder)
            if not is_single_release and idx <= len(batch_items):
                batch_items[idx - 1]["status"] = "done"
                _update_batch_progress(batch_items[idx - 1]["name"])
        else:
            failed_count += 1
            failed_albums.append(album)
            if _handle_album_failure(
                queue, album, job, err, chat_id, descargas_thread_id,
                idx, total_albums, is_single_release, item_type, batch_items, _update_batch_progress
            ):
                break

        with queue.lock:
            queue._save_queue_state()

    for t_idx, track in enumerate(original_tracks, 1):
        while queue.paused and not queue.cancel_requested and queue.running:
            time.sleep(1.0)

        if queue.cancel_requested:
            logger.info("Cancelación de descarga de canciones solicitada para '%s'. Abortando cola.", job.title)
            queue._send_reply(
                chat_id,
                f"🛑 <b>Descarga cancelada a petición del usuario.</b>\n"
                f"• <b>Tarea:</b> {job.title}\n"
                f"• <b>Canciones procesadas antes de cancelar:</b> {t_idx - 1}/{total_tracks}",
                descargas_thread_id,
            )
            break
        if not queue.running:
            break

        with queue.lock:
            queue.active_details = f"[Pista {t_idx}/{total_tracks}] {track.artist} - {track.title}"

        item_batch_idx = total_albums + t_idx - 1
        if not is_single_release and item_batch_idx < len(batch_items):
            batch_items[item_batch_idx]["status"] = "downloading"
            _update_batch_progress(batch_items[item_batch_idx]["name"])

        # 1. Check Navidrome library for single track
        existing_track = None
        if queue.navidrome:
            try:
                existing_track = queue.navidrome.find_best_match(track.title, track.artist, strict_artist=True)
            except Exception as ex:
                logger.warning("Error buscando canción '%s' en Navidrome: %s", track.title, ex)

        if existing_track:
            skipped_count += 1
            queue._clean_playlist_for_resolved_items(job, resolved_titles=[track.title])
            matched_album = existing_track.get("album", "Biblioteca")
            logger.info("La pista '%s' de '%s' ya existe en Navidrome (álbum: '%s'). Omitiendo.", track.title, track.artist, matched_album)
            if not is_single_release and item_batch_idx < len(batch_items):
                batch_items[item_batch_idx]["status"] = "skipped"
                _update_batch_progress(batch_items[item_batch_idx]["name"])
                queue._send_reply(
                    chat_id,
                    f"💿 <b>[Pista {t_idx}/{total_tracks}] Canción ya en tu biblioteca:</b>\n"
                    f"• <b>{track.artist}</b> — <i>{track.title}</i>\n"
                    f"✨ <i>Encontrada en Navidrome (en '<b>{matched_album}</b>'). Se omitió la re-descarga.</i>",
                    descargas_thread_id,
                )
            elif is_single_release and job.status_msg_id and queue.listener:
                queue.listener.edit_message_text(
                    chat_id,
                    job.status_msg_id,
                    f"💿 <b>{track.artist} — {track.title}</b> ya existe en Navidrome (álbum: '{matched_album}').",
                )
            continue

        # 2. Check local disk in _Singles
        clean_track = queue.downloader.sanitize_name(track.title).lower()
        clean_artist = queue.downloader.sanitize_name(track.artist).lower() if track.artist else ""
        candidate_singles_folders = [queue.downloader.download_dir / "_Singles"]
        if queue.downloader.library_dir:
            candidate_singles_folders.extend([
                queue.downloader.library_dir / "downloads" / "_Singles",
                queue.downloader.library_dir / "_Singles",
            ])

        on_disk = False
        for s_folder in candidate_singles_folders:
            if s_folder.is_dir():
                if any(
                    clean_track in f.name.lower() and (not clean_artist or clean_artist in f.name.lower())
                    for f in s_folder.iterdir()
                    if f.is_file() and f.suffix.lower() in ('.m4a', '.mp3', '.opus', '.webm', '.flac')
                ):
                    on_disk = True
                    break

        if on_disk:
            skipped_count += 1
            needs_navidrome_scan = True
            queue._clean_playlist_for_resolved_items(job, resolved_titles=[track.title])
            logger.info("La pista '%s' ya existe en _Singles en disco. Omitiendo.", track.title)
            if not is_single_release and item_batch_idx < len(batch_items):
                batch_items[item_batch_idx]["status"] = "skipped"
                _update_batch_progress(batch_items[item_batch_idx]["name"])
                queue._send_reply(
                    chat_id,
                    f"📁 <b>[Pista {t_idx}/{total_tracks}] Canción ya en disco:</b>\n"
                    f"• <b>{track.artist}</b> — <i>{track.title}</i>\n"
                    f"✨ <i>Ya disponible en <code>{queue.win_dest}\\downloads\\_Singles</code>. Se omitió la re-descarga.</i>",
                    descargas_thread_id,
                )
            elif is_single_release and job.status_msg_id and queue.listener:
                queue.listener.edit_message_text(
                    chat_id,
                    job.status_msg_id,
                    f"📁 <b>{track.artist} — {track.title}</b> ya está disponible en disco (_Singles).",
                )
            continue

        # 3. Real track download
        success, err = queue.downloader.download_track(track)
        if success:
            ok_count += 1
            if not is_single_release and item_batch_idx < len(batch_items):
                batch_items[item_batch_idx]["status"] = "done"
                _update_batch_progress(batch_items[item_batch_idx]["name"])
                queue._send_reply(
                    chat_id,
                    f"📥 <b>[Pista {t_idx}/{total_tracks}] Canción descargada:</b>\n"
                    f"• <b>{track.artist}</b> — <i>{track.title}</i>\n"
                    f"• <b>Carpeta:</b> <code>{queue.win_dest}\\_Singles</code>",
                    descargas_thread_id,
                )
            elif is_single_release and job.status_msg_id and queue.listener:
                queue.listener.edit_message_text(
                    chat_id,
                    job.status_msg_id,
                    f"✅ <b>{track.artist} — {track.title}</b> descargada con éxito en <code>{queue.win_dest}\\_Singles</code>.",
                )
        else:
            failed_count += 1
            failed_tracks.append(track)
            if getattr(queue, "state_tracker", None):
                queue.state_tracker.record_failed_item(
                    name=track.title,
                    artist=track.artist,
                    url=track.url,
                    reason=str(err),
                )
            if not is_single_release and item_batch_idx < len(batch_items):
                batch_items[item_batch_idx]["status"] = "failed"
                _update_batch_progress(batch_items[item_batch_idx]["name"])
                queue._send_reply(
                    chat_id,
                    f"⚠️ <b>[Pista {t_idx}/{total_tracks}] Error descargando canción:</b>\n"
                    f"• <b>{track.artist}</b> — <i>{track.title}</i>\n"
                    f"• <i>{err}</i>",
                    descargas_thread_id,
                )
            elif is_single_release and job.status_msg_id and queue.listener:
                queue.listener.edit_message_text(
                    chat_id,
                    job.status_msg_id,
                    f"⚠️ <b>Error descargando {track.artist} — {track.title}:</b> {err}",
                )

        with queue.lock:
            if queue.current_job:
                queue.current_job.tracks = original_tracks[t_idx:]
                queue._save_queue_state()

    if not is_single_release:
        retry_markup = None
        if failed_albums or failed_tracks:
            retry_token = uuid.uuid4().hex[:8]
            queue.save_retry_session(retry_token, {
                "chat_id": chat_id,
                "thread_id": descargas_thread_id,
                "title": job.title,
                "albums": [asdict(a) for a in failed_albums],
                "tracks": [asdict(t) for t in failed_tracks],
                "created_at": time.time(),
            })
            total_failed = len(failed_albums) + len(failed_tracks)
            retry_markup = {
                "inline_keyboard": [
                    [{"text": f"🔄 Descargar Fallidos ({total_failed})", "callback_data": f"retry_fail:{retry_token}"}]
                ]
            }

        _update_batch_progress("Completado", finished=True, reply_markup=retry_markup)
        if queue.cancel_requested or queue.consecutive_block_errors >= 3:
            final_icon = "🛑"
            final_title = "Descarga detenida / cancelada"
        else:
            final_icon = "✅" if failed_count == 0 else "⚠️"
            final_title = "¡Descarga finalizada con éxito!" if failed_count == 0 else f"Descarga finalizada con {failed_count} error{'es' if failed_count > 1 else ''}"
        queue._send_reply(
            chat_id,
            f"{final_icon} <b>{final_title}</b>\n\n"
            f"• <b>Tarea:</b> {job.title}\n"
            f"• <b>Descargados nuevos:</b> {ok_count}\n"
            f"• <b>Omitidos (ya en biblioteca/disco):</b> {skipped_count}\n"
            f"• <b>Fallidos:</b> {failed_count}\n"
            f"• <b>Ubicación:</b> <code>{queue.win_dest}</code>\n\n"
            f"💡 <i>Archivos catalogados, enriquecidos con plugins de Picard y organizados en la biblioteca.</i>",
            descargas_thread_id,
            reply_markup=retry_markup,
        )

    if queue.navidrome and (ok_count > 0 or needs_navidrome_scan):
        try:
            queue.navidrome.start_scan(full_scan=False)
            logger.info("Triggered Navidrome library scan after completing download job.")
        except Exception as se:
            logger.debug("Could not trigger Navidrome scan: %s", se)

    try:
        gc.collect()
    except Exception:
        pass
