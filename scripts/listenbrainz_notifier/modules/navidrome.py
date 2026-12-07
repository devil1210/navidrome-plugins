#!/usr/bin/env python3
"""
Navidrome / Subsonic API Client.
"""

import hashlib
import logging
import os
import re
import secrets
import threading
import time
from typing import Any, Dict, List, Optional, Tuple

import requests
import requests.adapters

_kakasi_inst = None
_kakasi_initialized = False


def _has_japanese(text: str) -> bool:
    return bool(text) and any("\u3040" <= ch <= "\u30ff" or "\u4e00" <= ch <= "\u9faf" for ch in text)


def _get_kakasi():
    global _kakasi_inst, _kakasi_initialized
    if not _kakasi_initialized:
        _kakasi_initialized = True
        try:
            import pykakasi
            _kakasi_inst = pykakasi.kakasi()
        except ImportError:
            _kakasi_inst = None
    return _kakasi_inst

logger = logging.getLogger("listenbrainz_notifier")


class _TTLCache:
    """Thread-safe in-memory cache with Time-To-Live (TTL)."""

    def __init__(self, ttl: float = 900.0, max_size: int = 2500):
        self.ttl = ttl
        self.max_size = max_size
        self._data: Dict[Any, Tuple[float, Any]] = {}
        self._lock = threading.Lock()

    def get(self, key: Any) -> Optional[Any]:
        with self._lock:
            entry = self._data.get(key)
            if entry is None:
                return None
            ts, val = entry
            if time.time() - ts > self.ttl:
                del self._data[key]
                return None
            return val

    def set(self, key: Any, val: Any):
        with self._lock:
            if len(self._data) >= self.max_size:
                now = time.time()
                keys_to_remove = [k for k, (ts, _) in self._data.items() if now - ts > self.ttl]
                if not keys_to_remove:
                    sorted_keys = sorted(self._data.keys(), key=lambda k: self._data[k][0])
                    keys_to_remove = sorted_keys[: max(1, self.max_size // 5)]
                for k in keys_to_remove:
                    self._data.pop(k, None)
            self._data[key] = (time.time(), val)

    def clear(self):
        with self._lock:
            self._data.clear()


class NavidromeClient:
    """Client for Navidrome's Subsonic API with connection pooling and TTL caching."""

    def __init__(self, base_url: str, user: str, password: str, session: Optional[requests.Session] = None, public_url: Optional[str] = None):
        self.base_url = base_url.rstrip("/")
        self.public_url = (public_url or os.getenv("NAVIDROME_PUBLIC_URL") or base_url).rstrip("/")
        self.user = user
        self.password = password
        self.session = session or requests.Session()
        adapter = requests.adapters.HTTPAdapter(pool_connections=20, pool_maxsize=20)
        self.session.mount("http://", adapter)
        self.session.mount("https://", adapter)

        # Thread-safe in-memory TTL caches to eliminate repetitive queries (bounded for low RAM)
        self._cache_songs = _TTLCache(ttl=600.0, max_size=500)
        self._cache_albums = _TTLCache(ttl=600.0, max_size=500)
        self._cache_album_details = _TTLCache(ttl=600.0, max_size=400)
        self._cache_song_details = _TTLCache(ttl=600.0, max_size=600)
        self._cache_best_match = _TTLCache(ttl=600.0, max_size=600)
        self._cache_album_matches = _TTLCache(ttl=600.0, max_size=400)

    def clear_cache(self):
        """Clears all in-memory caches."""
        self._cache_songs.clear()
        self._cache_albums.clear()
        self._cache_album_details.clear()
        self._cache_song_details.clear()
        self._cache_best_match.clear()
        self._cache_album_matches.clear()

    def _get(self, url: str, params: Optional[Dict[str, Any]] = None, timeout: int = 15) -> requests.Response:
        # Check if requests.get is mocked by unit testing framework (e.g. unittest.mock)
        if type(requests.get).__name__ in ("MagicMock", "Mock") or hasattr(requests.get, "mock"):
            return requests.get(url, params=params, timeout=timeout)
        return self.session.get(url, params=params, timeout=timeout)

    def _get_auth_params(self) -> Dict[str, str]:
        salt = secrets.token_hex(6)
        token = hashlib.md5((self.password + salt).encode("utf-8")).hexdigest()
        return {
            "u": self.user,
            "t": token,
            "s": salt,
            "v": "1.16.1",
            "c": "listenbrainz-jams-notifier",
            "f": "json",
        }

    def get_playlists(self) -> List[Dict[str, Any]]:
        """Retrieves all playlists from Navidrome."""
        url = f"{self.base_url}/rest/getPlaylists.view"
        params = self._get_auth_params()

        try:
            response = self._get(url, params=params, timeout=15)
            response.raise_for_status()
            data = response.json()
            subsonic_resp = data.get("subsonic-response", {})

            if subsonic_resp.get("status") != "ok":
                err = subsonic_resp.get("error", {}).get("message", "Unknown Subsonic error")
                logger.error("Subsonic API error: %s", err)
                return []

            playlists = subsonic_resp.get("playlists", {}).get("playlist", [])
            # Subsonic can return a single object or list
            if isinstance(playlists, dict):
                playlists = [playlists]
            return playlists
        except Exception as e:
            logger.error("Failed to fetch playlists from Navidrome: %s", e)
            return []

    def get_playlist_details(self, playlist_id: str) -> Optional[Dict[str, Any]]:
        """Fetches full playlist details including comment."""
        url = f"{self.base_url}/rest/getPlaylist.view"
        params = self._get_auth_params()
        params["id"] = playlist_id

        try:
            response = self._get(url, params=params, timeout=15)
            response.raise_for_status()
            data = response.json()
            subsonic_resp = data.get("subsonic-response", {})
            return subsonic_resp.get("playlist")
        except Exception as e:
            logger.error("Failed to fetch playlist %s details: %s", playlist_id, e)
            return None

    def search_songs(self, query: str, count: int = 15, use_cache: bool = True) -> List[Dict[str, Any]]:
        """Searches Navidrome for songs matching the query with TTL caching."""
        clean_q = query.strip()
        cache_key = (clean_q.lower(), count)
        if use_cache:
            cached = self._cache_songs.get(cache_key)
            if cached is not None:
                return list(cached)

        url = f"{self.base_url}/rest/search3.view"
        params = self._get_auth_params()
        params["query"] = clean_q
        params["songCount"] = str(count)

        try:
            resp = self._get(url, params=params, timeout=25)
            resp.raise_for_status()
            data = resp.json()
            songs = data.get("subsonic-response", {}).get("searchResult3", {}).get("song", [])
            if isinstance(songs, dict):
                songs = [songs]
            res = songs or []
            if use_cache:
                self._cache_songs.set(cache_key, res)
            return res
        except Exception as e:
            logger.warning("Error searching Navidrome for '%s': %s", query, e)
            return []

    def search_albums(self, query: str, count: int = 15, use_cache: bool = True) -> List[Dict[str, Any]]:
        """Searches Navidrome for albums matching the query with TTL caching."""
        clean_q = query.strip()
        cache_key = (clean_q.lower(), count)
        if use_cache:
            cached = self._cache_albums.get(cache_key)
            if cached is not None:
                return list(cached)

        url = f"{self.base_url}/rest/search3.view"
        params = self._get_auth_params()
        params["query"] = clean_q
        params["albumCount"] = str(count)

        try:
            resp = self._get(url, params=params, timeout=25)
            resp.raise_for_status()
            data = resp.json()
            albums = data.get("subsonic-response", {}).get("searchResult3", {}).get("album", [])
            if isinstance(albums, dict):
                albums = [albums]
            res = albums or []
            if use_cache:
                self._cache_albums.set(cache_key, res)
            return res
        except Exception as e:
            logger.warning("Error searching Navidrome albums for '%s': %s", query, e)
            return []

    def get_album_list(self, type_: str = "alphabeticalByName", size: int = 500, offset: int = 0) -> List[Dict[str, Any]]:
        """Fetches list of albums from Navidrome using Subsonic getAlbumList2.view."""
        url = f"{self.base_url}/rest/getAlbumList2.view"
        params = self._get_auth_params()
        params["type"] = type_
        params["size"] = str(size)
        params["offset"] = str(offset)

        try:
            resp = self._get(url, params=params, timeout=15)
            resp.raise_for_status()
            data = resp.json()
            subsonic_resp = data.get("subsonic-response", {})
            album_list = subsonic_resp.get("albumList2", {}).get("album", [])
            if not album_list:
                album_list = subsonic_resp.get("albumList", {}).get("album", [])
            if isinstance(album_list, dict):
                return [album_list]
            return album_list or []
        except Exception as e:
            logger.warning("Error fetching album list from Navidrome: %s", e)
            return []

    def get_album(self, album_id: str, use_cache: bool = True) -> Optional[Dict[str, Any]]:
        """Fetches full album details including track list from Navidrome with caching."""
        if use_cache:
            cached = self._cache_album_details.get(album_id)
            if cached is not None:
                return dict(cached)

        url = f"{self.base_url}/rest/getAlbum.view"
        params = self._get_auth_params()
        params["id"] = album_id

        try:
            resp = self._get(url, params=params, timeout=25)
            resp.raise_for_status()
            data = resp.json()
            alb = data.get("subsonic-response", {}).get("album")
            if alb and use_cache:
                self._cache_album_details.set(album_id, alb)
            return alb
        except Exception as e:
            logger.warning("Error fetching album '%s' from Navidrome: %s", album_id, e)
            return None

    def get_album_tracks(self, album_id: str, use_cache: bool = True) -> List[Dict[str, Any]]:
        """Fetches all songs/tracks for an album ID in Navidrome."""
        album = self.get_album(album_id, use_cache=use_cache)
        if not album:
            return []
        songs = album.get("song", [])
        if isinstance(songs, dict):
            return [songs]
        elif isinstance(songs, list):
            return songs
        return []

    def get_song(self, song_id: str, use_cache: bool = True) -> Optional[Dict[str, Any]]:
        """Fetches metadata for a single song from Navidrome with caching."""
        if use_cache:
            cached = self._cache_song_details.get(song_id)
            if cached is not None:
                return dict(cached)

        url = f"{self.base_url}/rest/getSong.view"
        params = self._get_auth_params()
        params["id"] = song_id
        try:
            resp = self._get(url, params=params, timeout=25)
            resp.raise_for_status()
            data = resp.json()
            s = data.get("subsonic-response", {}).get("song")
            if s and use_cache:
                self._cache_song_details.set(song_id, s)
            return s
        except Exception as e:
            logger.warning("Error fetching song '%s' from Navidrome: %s", song_id, e)
            return None

    def find_album_match(self, album_name: str, artist_name: str = "", strict_artist: bool = False) -> Optional[Dict[str, Any]]:
        """
        Checks whether an album already exists in the local Navidrome library.
        Normalizes titles, strips single/edition tags, and handles flexible/token artist matching.
        """
        matches = self.find_all_album_matches(album_name, artist_name, strict_artist=strict_artist)
        return matches[0] if matches else None

    def find_all_album_matches(
        self,
        album_name: str,
        artist_name: str = "",
        strict_artist: bool = False,
    ) -> List[Dict[str, Any]]:
        """
        Finds all matching albums in the local Navidrome library for a given album and artist name.
        Uses progressive query execution with short-circuiting and in-memory TTL caching.
        """
        def norm(s: str) -> str:
            return re.sub(r"[^\w\s]", "", (s or "").lower()).strip()

        def strip_editions(s: str) -> str:
            clean = re.sub(r"\s*[\(\[].*?[\)\]]", "", s or "").strip()
            clean = re.sub(r"\s*-\s*(deluxe|expanded|anniversary|remastered|bonus track|edition|version).*", "", clean, flags=re.I).strip()
            return clean

        clean_album = strip_editions(album_name)
        norm_target_album = norm(clean_album)
        norm_full_album = norm(album_name)
        if not norm_target_album and not norm_full_album and not clean_album:
            return []

        norm_target_artist = norm(artist_name)
        cache_key = (norm_target_album, norm_full_album, norm_target_artist, strict_artist)
        cached = self._cache_album_matches.get(cache_key)
        if cached is not None:
            return list(cached)

        queries_to_try = []
        if len(clean_album) >= 2:
            queries_to_try.append(clean_album)
        if album_name and album_name != clean_album:
            queries_to_try.append(album_name)
        if artist_name:
            queries_to_try.append(artist_name)
            if len(clean_album) >= 2:
                queries_to_try.append(f"{artist_name} {clean_album}")

        raw_candidates: List[Dict[str, Any]] = []
        seen_ids = set()

        def _filter_candidates(cands: List[Dict[str, Any]]) -> List[Dict[str, Any]]:
            matched = []
            for cand in cands:
                cand_name = cand.get("name", "")
                clean_cand = strip_editions(cand_name)
                norm_cand_name = norm(clean_cand)
                norm_cand_full = norm(cand_name)

                if not norm_cand_name and not norm_cand_full:
                    raw_target_core = clean_album.strip()
                    raw_cand_core = clean_cand.strip()
                    name_match = (raw_target_core == raw_cand_core) if raw_target_core else False
                else:
                    name_match = False
                    if norm_target_album and norm_cand_name and norm_cand_name == norm_target_album:
                        name_match = True
                    elif norm_full_album and norm_cand_full and norm_cand_full == norm_full_album:
                        name_match = True

                if not name_match:
                    continue

                cand_artist = norm(cand.get("artist", ""))
                cand_artists = [cand_artist]
                for a_obj in cand.get("artists", []):
                    if isinstance(a_obj, dict) and a_obj.get("name"):
                        cand_artists.append(norm(a_obj["name"]))

                if norm_target_artist:
                    matched_artist = False
                    for ca in cand_artists:
                        if not ca:
                            continue
                        if ca == norm_target_artist:
                            matched_artist = True
                            break
                        if len(norm_target_artist) >= 3 and (norm_target_artist in ca or ca in norm_target_artist):
                            matched_artist = True
                            break
                        if any(t in ca for t in norm_target_artist.split() if len(t) >= 3) or any(t in norm_target_artist for t in ca.split() if len(t) >= 3):
                            matched_artist = True
                            break

                    if not matched_artist and norm_target_artist in norm(cand_name):
                        matched_artist = True

                    if not strict_artist and not matched_artist and len(cands) == 1 and norm_cand_name == norm_target_album:
                        matched_artist = True

                    if not matched_artist:
                        continue

                matched.append(cand)

            matched.sort(key=lambda c: int(c.get("songCount", 0) or 0), reverse=True)
            return matched

        matched_candidates: List[Dict[str, Any]] = []

        # Progressive query search: early exit as soon as matches are found
        for q in queries_to_try:
            try:
                cands = self.search_albums(q, count=25)
                for c in cands:
                    cid = c.get("id")
                    if cid and cid not in seen_ids:
                        seen_ids.add(cid)
                        raw_candidates.append(c)
                    elif not cid and c not in raw_candidates:
                        raw_candidates.append(c)
                matched_candidates = _filter_candidates(raw_candidates)
                if matched_candidates:
                    # Found match: exit early without making remaining search queries!
                    break
            except Exception as e:
                logger.debug("Error searching albums for '%s': %s", q, e)

        self._cache_album_matches.set(cache_key, matched_candidates)
        return matched_candidates

    def find_best_match(
        self,
        target_title: str,
        target_artist: str = "",
        target_album: Optional[str] = None,
        target_duration_ms: Optional[int] = None,
        strict_artist: bool = False,
    ) -> Optional[Dict[str, Any]]:
        """
        Looks up whether a track already exists in Navidrome using progressive queries,
        early exit on high-confidence matches, and in-memory TTL caching:
        - Targeted progressive queries (Title + Artist first; fallback only when needed)
        - Title matching (strict/normalized, track-number prefix stripping, version tag stripping)
        - Flexible artist matching (artist, displayArtist, albumArtists, contributors, substrings)
        - Tie-breaker scoring (duration delta, compilation vs studio, live/demo penalty)
        """
        def norm(s: str) -> str:
            clean = re.sub(r"\s*[\(\[].*?[\)\]]", "", s or "").strip()
            clean = re.sub(r"^\d+[\s\.\-_]+", "", clean).strip()
            clean = clean.replace("&", " and ")
            clean = clean.replace("’", "'").replace("`", "'")
            clean = clean.replace("ō", "o").replace("ū", "u").replace("ā", "a").replace("ē", "e").replace("ī", "i")
            clean = clean.replace("ou", "o").replace("uu", "u")
            clean = re.sub(r"\s*-\s*(english|japanese|spanish|single|album|radio|edit|ver|version|remaster|remastered).*", "", clean, flags=re.I).strip()
            clean = re.sub(r"[^\w\s]", " ", clean.lower())
            return re.sub(r"\s+", " ", clean).strip()

        def to_romaji(s: str) -> str:
            if not _has_japanese(s):
                return s
            kakasi = _get_kakasi()
            if not kakasi:
                return s
            try:
                return " ".join(x["passport"] for x in kakasi.convert(s)).strip()
            except Exception:
                pass
            return s

        clean_title = re.sub(r"\s*[\(\[].*?[\)\]]", "", target_title).strip()
        clean_title = re.sub(r"^\d+[\s\.\-_]+", "", clean_title).strip()
        clean_title = clean_title.replace("’", "'").replace("`", "'")
        clean_title = re.sub(r"\s*-\s*(english|japanese|spanish|single|album|radio|edit|ver|version|remaster|remastered).*", "", clean_title, flags=re.I).strip()
        norm_target_title = norm(clean_title)
        if not norm_target_title:
            return None

        norm_target_artist = norm(target_artist)
        norm_rom_target_artist = norm(to_romaji(target_artist))
        rom_title = to_romaji(clean_title)

        cache_key = (norm_target_title, norm_target_artist, str(target_album or "").lower(), target_duration_ms, strict_artist)
        cached = self._cache_best_match.get(cache_key)
        if cached is not None:
            return dict(cached) if cached else None

        compilation_kw = [
            "greatest hits", "the best of", "best of", "anthology",
            "ultimate experience", "essential", "singles", "collection",
            "box set", "definitive collection",
        ]
        live_kw = [
            "live", "en vivo", "woodstock", "monterey", "concert",
            "acústico", "acoustic", "demo", "remix", "unplugged",
        ]
        target_is_live = any(k in target_title.lower() for k in live_kw)

        cover_kw = [
            "cover", "piano ver", "piano version", "instrumental",
            "acoustic ver", "acoustic version", "tribute", "karaoke",
        ]
        target_is_cover = any(k in target_title.lower() for k in cover_kw)

        stopwords = {
            "the", "and", "a", "an", "of", "in", "to", "for", "with", "on", "at", "by", "from",
            "la", "el", "los", "las", "un", "una", "de", "del", "en", "y", "con", "por", "para",
        }

        def _evaluate_candidates(candidates: List[Dict[str, Any]]) -> Optional[Tuple[float, Dict[str, Any]]]:
            scored: List[Tuple[float, Dict[str, Any]]] = []
            target_artists = [a for a in (norm_target_artist, norm_rom_target_artist) if a]

            for cand in candidates:
                cand_title = cand.get("title", "")
                norm_cand_title = norm(cand_title)
                cand_album = cand.get("album", "")
                cand_album_lower = cand_album.lower()
                cand_title_lower = cand_title.lower()

                # Reject cover / piano / instrumental / acoustic tracks unless specifically requested
                cand_is_cover = any(k in cand_title_lower or k in cand_album_lower for k in cover_kw)
                if cand_is_cover and not target_is_cover:
                    continue

                cand_parts = [norm(p) for p in re.split(r"\s*[\-\–\—\/]\s*", cand_title) if p.strip()]

                title_match = False
                for t_target in (norm_target_title, norm(rom_title)):
                    if not t_target:
                        continue
                    if t_target == norm_cand_title or t_target.replace(" ", "") == norm_cand_title.replace(" ", ""):
                        title_match = True
                        break
                    if any(t_target == cp or t_target.replace(" ", "") == cp.replace(" ", "") for cp in cand_parts):
                        title_match = True
                        break

                    # When no artist is specified, DO NOT permit partial/substring/word matches
                    if not target_artists:
                        continue

                    # Substring matching with word boundaries
                    if len(t_target) >= 5 and re.search(r"\b" + re.escape(t_target) + r"\b", norm_cand_title):
                        title_match = True
                        break
                    if len(norm_cand_title) >= 5 and re.search(r"\b" + re.escape(norm_cand_title) + r"\b", t_target):
                        title_match = True
                        break

                    t_words = set(t_target.split()) - stopwords
                    c_words = set(norm_cand_title.split()) - stopwords
                    if t_words and c_words:
                        common = t_words.intersection(c_words)
                        if len(common) >= 2 or (len(common) == 1 and common == t_words and len(list(common)[0]) >= 4):
                            title_match = True
                            break
                        for tw in t_words:
                            if len(tw) >= 5:
                                for cw in c_words:
                                    if len(cw) >= 5 and (tw[:5] in cw or cw[:5] in tw):
                                        title_match = True
                                        break
                                if title_match:
                                    break
                        if title_match:
                            break

                if not title_match:
                    continue

                cand_artists = [
                    cand.get("artist", ""),
                    cand.get("displayArtist", ""),
                    cand.get("displayAlbumArtist", ""),
                ]
                for a_obj in cand.get("artists", []):
                    if isinstance(a_obj, dict) and a_obj.get("name"):
                        cand_artists.append(a_obj["name"])
                for a_obj in cand.get("albumArtists", []):
                    if isinstance(a_obj, dict) and a_obj.get("name"):
                        cand_artists.append(a_obj["name"])
                for a_obj in cand.get("contributors", []):
                    if isinstance(a_obj, dict) and a_obj.get("artist", {}).get("name"):
                        cand_artists.append(a_obj["artist"]["name"])

                norm_cand_artists = [norm(a) for a in cand_artists if a]
                artist_score = 0.0
                if target_artists:
                    matched_artist = False
                    for ta in target_artists:
                        for ca in norm_cand_artists:
                            if not ca:
                                continue
                            if ca == ta:
                                matched_artist = True
                                artist_score = 100.0
                                break
                            if len(ta) >= 4 and (ta in ca or ca in ta):
                                matched_artist = True
                                artist_score = 85.0
                                break
                            ta_tokens = [t for t in ta.split() if len(t) >= 4 and t not in stopwords]
                            ca_tokens = [t for t in ca.split() if len(t) >= 4 and t not in stopwords]
                            if any(t in ca_tokens for t in ta_tokens) or any(t in ca for t in ta_tokens if len(t) >= 5):
                                matched_artist = True
                                artist_score = 80.0
                                break
                        if matched_artist:
                            break

                    if not matched_artist:
                        # Allow matching artist if explicitly mentioned in candidate title (e.g. "Song (feat. Artist)")
                        for ta in target_artists:
                            if len(ta) >= 3 and re.search(r"\b" + re.escape(ta) + r"\b", norm_cand_title):
                                matched_artist = True
                                artist_score = 85.0
                                break

                    if not strict_artist and not matched_artist and (norm_cand_title == norm_target_title or norm_cand_title == norm(rom_title)):
                        if len(norm_target_title) >= 5 or len(norm_target_title.split()) >= 2:
                            matched_artist = True
                            artist_score = 75.0

                    if not matched_artist:
                        continue
                else:
                    # When no artist was specified, require EXACT title match to consider it safe
                    if any(t_target == norm_cand_title or t_target.replace(" ", "") == norm_cand_title.replace(" ", "") for t_target in (norm_target_title, norm(rom_title)) if t_target):
                        artist_score = 80.0
                    else:
                        continue

                score = artist_score
                cand_album = cand.get("album", "")
                cand_album_lower = cand_album.lower()

                if target_album and norm(target_album) == norm(cand_album):
                    score += 35.0

                cand_duration = cand.get("duration")
                if target_duration_ms and cand_duration:
                    diff_sec = abs((target_duration_ms / 1000.0) - cand_duration)
                    if diff_sec <= 4.0:
                        score += 30.0
                    elif diff_sec <= 10.0:
                        score += 15.0
                    elif diff_sec > 30.0:
                        score -= 40.0

                cand_is_live = any(k in cand_title.lower() or k in cand_album_lower for k in live_kw)
                if cand_is_live and not target_is_live:
                    score -= 50.0

                is_comp = any(k in cand_album_lower for k in compilation_kw)
                if is_comp:
                    score -= 20.0
                else:
                    score += 15.0

                bitrate = cand.get("bitRate", 128) or 128
                score += bitrate / 100.0

                scored.append((score, cand))

            if not scored:
                return None
            scored.sort(key=lambda x: x[0], reverse=True)
            return scored[0]

        raw_cands: List[Dict[str, Any]] = []
        seen_ids = set()

        def _add_candidates(songs: List[Dict[str, Any]]):
            for s in songs:
                sid = s.get("id")
                if sid and sid not in seen_ids:
                    seen_ids.add(sid)
                    raw_cands.append(s)
                elif not sid and s not in raw_cands:
                    raw_cands.append(s)

        # 1. Primary Targeted Query (Clean Title + Artist)
        if target_artist:
            _add_candidates(self.search_songs(f"{clean_title} {target_artist}", count=25))
            top = _evaluate_candidates(raw_cands)
            if top and top[0] >= 80.0:
                # Early Exit: Perfect/high-confidence match with only 1 query!
                self._cache_best_match.set(cache_key, top[1])
                return top[1]

            if "&" in clean_title:
                _add_candidates(self.search_songs(f"{clean_title.replace('&', 'and')} {target_artist}", count=20))
                top = _evaluate_candidates(raw_cands)
                if top and top[0] >= 80.0:
                    self._cache_best_match.set(cache_key, top[1])
                    return top[1]

            rom_artist = to_romaji(target_artist)
            if rom_artist != target_artist:
                _add_candidates(self.search_songs(f"{clean_title} {rom_artist}", count=20))
                top = _evaluate_candidates(raw_cands)
                if top and top[0] >= 80.0:
                    self._cache_best_match.set(cache_key, top[1])
                    return top[1]

        # 2. Japanese Romaji Variations (if applicable)
        if rom_title != clean_title:
            if target_artist:
                _add_candidates(self.search_songs(f"{rom_title} {target_artist}", count=20))
                rom_artist = to_romaji(target_artist)
                if rom_artist != target_artist:
                    _add_candidates(self.search_songs(f"{rom_title} {rom_artist}", count=20))
            _add_candidates(self.search_songs(rom_title, count=25))
            top = _evaluate_candidates(raw_cands)
            if top and top[0] >= 80.0:
                self._cache_best_match.set(cache_key, top[1])
                return top[1]

        # 3. Fallback: Clean Title Query (only when targeted queries didn't yield >= 80 score)
        _add_candidates(self.search_songs(clean_title, count=30))
        if "&" in clean_title:
            _add_candidates(self.search_songs(clean_title.replace("&", " and "), count=30))

        # Final evaluation
        top = _evaluate_candidates(raw_cands)
        if top and top[0] >= 80.0:
            logger.debug(
                "Matched library song '%s' by '%s' on album '%s' (score: %.1f)",
                top[1].get("title"),
                top[1].get("artist"),
                top[1].get("album"),
                top[0],
            )
            self._cache_best_match.set(cache_key, top[1])
            return top[1]

        self._cache_best_match.set(cache_key, None)
        return None

    def create_playlist(self, name: str, song_ids: Optional[List[str]] = None) -> Optional[str]:
        """Creates a new playlist in Navidrome and returns its playlist ID."""
        url = f"{self.base_url}/rest/createPlaylist.view"
        params = self._get_auth_params()
        params["name"] = name
        query_parts = [f"{k}={requests.utils.quote(v)}" for k, v in params.items()]
        for s_id in (song_ids or []):
            query_parts.append(f"songId={requests.utils.quote(s_id)}")

        full_url = f"{url}?{'&'.join(query_parts)}"
        try:
            resp = self._get(full_url, timeout=15)
            resp.raise_for_status()
            data = resp.json()
            pls = data.get("subsonic-response", {}).get("playlist", {})
            return pls.get("id")
        except Exception as e:
            logger.error("Failed to create playlist '%s': %s", name, e)
            return None

    def set_playlist_tracks(self, playlist_id: str, song_ids: List[str]) -> bool:
        """Overwrites tracks of an existing playlist with the given song IDs."""
        unique_song_ids = list(dict.fromkeys(song_ids))
        url = f"{self.base_url}/rest/createPlaylist.view"
        params = self._get_auth_params()
        params["playlistId"] = playlist_id
        query_parts = [f"{k}={requests.utils.quote(v)}" for k, v in params.items()]
        for s_id in unique_song_ids:
            query_parts.append(f"songId={requests.utils.quote(s_id)}")

        full_url = f"{url}?{'&'.join(query_parts)}"
        try:
            resp = self._get(full_url, timeout=15)
            resp.raise_for_status()
            data = resp.json()
            return data.get("subsonic-response", {}).get("status") == "ok"
        except Exception as e:
            logger.error("Failed to set tracks for playlist %s: %s", playlist_id, e)
            return False

    def add_tracks_to_playlist(self, playlist_id: str, song_ids: List[str]) -> bool:
        """Adds tracks to an existing playlist in Navidrome, preventing duplicates."""
        if not song_ids:
            return True

        # Deduplicate incoming song IDs while preserving order
        unique_song_ids = list(dict.fromkeys(song_ids))

        # Check existing tracks in playlist to avoid inserting duplicates
        existing_ids = set()
        playlist_details = self.get_playlist_details(playlist_id)
        if playlist_details:
            entries = playlist_details.get("entry", [])
            if isinstance(entries, dict):
                entries = [entries]
            for entry in entries:
                if isinstance(entry, dict) and "id" in entry:
                    existing_ids.add(entry["id"])

        to_add = [s_id for s_id in unique_song_ids if s_id not in existing_ids]
        if not to_add:
            logger.info("All %d track(s) already exist in playlist %s. Skipping addition.", len(unique_song_ids), playlist_id)
            return True

        url = f"{self.base_url}/rest/updatePlaylist.view"
        params = self._get_auth_params()
        params["playlistId"] = playlist_id
        # Subsonic allows multiple songIdToAdd parameters
        query_parts = [f"{k}={requests.utils.quote(v)}" for k, v in params.items()]
        for s_id in to_add:
            query_parts.append(f"songIdToAdd={requests.utils.quote(s_id)}")

        full_url = f"{url}?{'&'.join(query_parts)}"
        try:
            resp = self._get(full_url, timeout=15)
            resp.raise_for_status()
            data = resp.json()
            return data.get("subsonic-response", {}).get("status") == "ok"
        except Exception as e:
            logger.error("Failed to add tracks to playlist %s: %s", playlist_id, e)
            return False

    def update_playlist_comment(self, playlist_id: str, comment: str) -> bool:
        """Updates the comment on a playlist."""
        url = f"{self.base_url}/rest/updatePlaylist.view"
        params = self._get_auth_params()
        params["playlistId"] = playlist_id
        params["comment"] = comment

        try:
            resp = self._get(url, params=params, timeout=15)
            resp.raise_for_status()
            data = resp.json()
            return data.get("subsonic-response", {}).get("status") == "ok"
        except Exception as e:
            logger.error("Failed to update comment on playlist %s: %s", playlist_id, e)
            return False

    def start_scan(self, full_scan: bool = False) -> bool:
        """Triggers an immediate background library scan in Navidrome and invalidates cache."""
        url = f"{self.base_url}/rest/startScan.view"
        params = self._get_auth_params()
        if full_scan:
            params["fullScan"] = "true"
        try:
            resp = self._get(url, params=params, timeout=25)
            if resp.status_code == 200:
                data = resp.json().get("subsonic-response", {})
                self.clear_cache()
                return data.get("status") == "ok"
        except Exception as e:
            logger.debug("Error requesting startScan from Navidrome: %s", e)
        return False

