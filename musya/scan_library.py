#!/usr/bin/env python3

import argparse
import hashlib
import json
import os
import re
from datetime import datetime, timezone
from pathlib import Path

from mutagen import File as MutagenFile


AUDIO_EXTENSIONS = {
    ".mp3", ".flac", ".m4a", ".mp4",
    ".ogg", ".opus", ".wav", ".aiff",
    ".ape", ".wv", ".tta", ".wma",
}


def clean(value):
    if value is None:
        return None

    if isinstance(value, (list, tuple)):
        if not value:
            return None
        value = value[0]

    if hasattr(value, "text"):
        value = value.text

    if isinstance(value, bytes):
        value = value.decode("utf-8", errors="replace")

    value = str(value).strip()

    if not value:
        return None

    return value


def get_tag(tags, *keys):
    if not tags:
        return None

    for key in keys:
        try:
            value = tags.get(key)
        except (AttributeError, TypeError):
            value = None

        result = clean(value)

        if result:
            return result

    return None


def parse_number(value):
    if not value:
        return None

    match = re.search(r"\d+", str(value))
    return int(match.group()) if match else None


def parse_isrc(tags):
    value = get_tag(
        tags,
        "ISRC",
        "TSRC",
        "----:com.apple.iTunes:ISRC",
        "isrc",
    )

    if not value:
        return None

    value = re.sub(r"[^A-Za-z0-9]", "", value).upper()

    if len(value) == 12:
        return value

    return None


def has_artwork(audio):
    if audio is None:
        return False

    if getattr(audio, "pictures", None):
        if audio.pictures:
            return True

    tags = getattr(audio, "tags", None)

    if not tags:
        return False

    for key in tags.keys():
        key = str(key).upper()

        if key.startswith("APIC") or key == "COVR":
            return True

    return False


def stable_id(relative_path):
    # ID зависит от относительного пути, а не от абсолютного расположения
    return hashlib.sha256(
        relative_path.encode("utf-8")
    ).hexdigest()[:24]


def scan_track(path, root):
    try:
        audio = MutagenFile(path, easy=False)

        if audio is None:
            return None

        tags = audio.tags
        info = audio.info

        relative_path = path.relative_to(root).as_posix()

        title = get_tag(tags, "TIT2", "\u00a9nam", "TITLE", "title")
        artist = get_tag(tags, "TPE1", "\u00a9ART", "ARTIST", "artist")
        album = get_tag(tags, "TALB", "\u00a9alb", "ALBUM", "album")
        album_artist = get_tag(
            tags, "TPE2", "aART", "ALBUMARTIST", "ALBUM ARTIST"
        )

        track_number = get_tag(tags, "TRCK", "trkn", "TRACKNUMBER")
        disc_number = get_tag(tags, "TPOS", "disk", "DISCNUMBER")

        date = get_tag(tags, "TDRC", "\u00a9day", "DATE", "YEAR")
        genre = get_tag(tags, "TCON", "\u00a9gen", "GENRE", "genre")

        duration = getattr(info, "length", None)
        bitrate = getattr(info, "bitrate", None)
        sample_rate = getattr(info, "sample_rate", None)
        channels = getattr(info, "channels", None)

        return {
            "id": stable_id(relative_path),
            "path": relative_path,
            "filename": path.name,

            "title": title or path.stem,
            "artist": artist,
            "album": album,
            "album_artist": album_artist,

            "track_number": parse_number(track_number),
            "disc_number": parse_number(disc_number),

            "date": date,
            "genre": genre,
            "isrc": parse_isrc(tags),

            "duration_ms": round(duration * 1000) if duration else None,

            "audio": {
                "bitrate": bitrate,
                "sample_rate": sample_rate,
                "channels": channels,
                "codec": type(info).__name__ if info else None,
            },

            "artwork_embedded": has_artwork(audio),

            "file": {
                "size": path.stat().st_size,
                "modified_at": datetime.fromtimestamp(
                    path.stat().st_mtime,
                    tz=timezone.utc
                ).isoformat(),
            },

            "matching": {
                "spotify_id": None,
                "match_method": None,
                "match_confidence": None,
            },
        }

    except Exception as error:
        print(f"[ERROR] {path}: {error}")
        return None


def main():
    parser = argparse.ArgumentParser(
        description="Scan Musya music library and export metadata to JSON"
    )

    parser.add_argument(
        "--music-dir",
        default=str(Path.home() / "disk" / "Music"),
    )

    parser.add_argument(
        "--output",
        default="library.json",
    )

    args = parser.parse_args()

    root = Path(args.music_dir).expanduser().resolve()
    output = Path(args.output).expanduser().resolve()

    if not root.is_dir():
        raise SystemExit(f"Music directory not found: {root}")

    tracks = []
    errors = 0

    print(f"Scanning: {root}")

    files = sorted(
        path for path in root.rglob("*")
        if path.is_file() and path.suffix.lower() in AUDIO_EXTENSIONS
    )

    print(f"Found {len(files)} audio files")

    for index, path in enumerate(files, 1):
        track = scan_track(path, root)

        if track:
            tracks.append(track)
        else:
            errors += 1

        if index % 100 == 0 or index == len(files):
            print(f"[{index}/{len(files)}] processed")

    result = {
        "schema_version": 1,
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "source": {
            "root": str(root),
            "total_files": len(files),
        },
        "statistics": {
            "scanned": len(files),
            "exported": len(tracks),
            "errors": errors,
            "with_isrc": sum(bool(t["isrc"]) for t in tracks),
            "with_artwork": sum(t["artwork_embedded"] for t in tracks),
        },
        "tracks": tracks,
    }

    output.parent.mkdir(parents=True, exist_ok=True)

    with output.open("w", encoding="utf-8") as file:
        json.dump(result, file, ensure_ascii=False, indent=2)

    print()
    print("Scan complete")
    print(f"Exported: {len(tracks)}")
    print(f"Errors: {errors}")
    print(f"With ISRC: {result['statistics']['with_isrc']}")
    print(f"With artwork: {result['statistics']['with_artwork']}")
    print(f"Output: {output}")


if __name__ == "__main__":
    main()

