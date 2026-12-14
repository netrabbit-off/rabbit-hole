#!/usr/bin/env python3

import argparse
import json
import sys
import time
from pathlib import Path
from datetime import datetime, timezone

import librosa
import numpy as np


SAMPLE_RATE = 22050
SEGMENT_DURATION = 20
SEGMENTS_COUNT = 3

DEFAULT_LIBRARY = Path.home() / "RabbitHole/musya/library.json"
DEFAULT_MUSIC_DIR = Path.home() / "disk/Music"
DEFAULT_OUTPUT = Path.home() / "RabbitHole/musya/audio_features.json"


FEATURE_NAMES = (
    [f"mfcc_mean_{i}" for i in range(13)]
    + [f"mfcc_std_{i}" for i in range(13)]
    + [f"chroma_{i}" for i in range(12)]
    + [f"contrast_{i}" for i in range(7)]
    + [
        "spectral_centroid",
        "spectral_bandwidth",
        "spectral_rolloff",
        "rms_energy",
        "zero_crossing_rate",
        "tempo",
    ]
)


def load_json(path):
    with path.open("r", encoding="utf-8") as file:
        return json.load(file)


def save_json_atomic(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)

    temp_path = path.with_suffix(path.suffix + ".tmp")

    with temp_path.open("w", encoding="utf-8") as file:
        json.dump(data, file, ensure_ascii=False, indent=2)

    temp_path.replace(path)


def get_file_signature(path):
    stat = path.stat()

    return {
        "size": stat.st_size,
        "mtime_ns": stat.st_mtime_ns,
    }


def get_segment_offsets(duration):
    if duration <= SEGMENT_DURATION:
        return [0.0]

    max_offset = duration - SEGMENT_DURATION

    return [
        0.0,
        max_offset / 2,
        max_offset,
    ]


def extract_features(y, sr):
    if len(y) < sr * 3:
        raise ValueError("Audio segment is too short")

    mfcc = librosa.feature.mfcc(
        y=y,
        sr=sr,
        n_mfcc=13,
    )

    chroma = librosa.feature.chroma_stft(
        y=y,
        sr=sr,
    )

    contrast = librosa.feature.spectral_contrast(
        y=y,
        sr=sr,
    )

    centroid = librosa.feature.spectral_centroid(
        y=y,
        sr=sr,
    )

    bandwidth = librosa.feature.spectral_bandwidth(
        y=y,
        sr=sr,
    )

    rolloff = librosa.feature.spectral_rolloff(
        y=y,
        sr=sr,
    )

    rms = librosa.feature.rms(y=y)

    zcr = librosa.feature.zero_crossing_rate(y)

    tempo, _ = librosa.beat.beat_track(
        y=y,
        sr=sr,
    )

    tempo = float(np.asarray(tempo).mean())

    values = np.concatenate([
        np.mean(mfcc, axis=1),
        np.std(mfcc, axis=1),
        np.mean(chroma, axis=1),
        np.mean(contrast, axis=1),
        [
            float(np.mean(centroid)),
            float(np.mean(bandwidth)),
            float(np.mean(rolloff)),
            float(np.mean(rms)),
            float(np.mean(zcr)),
            tempo,
        ],
    ])

    return values.astype(np.float32)


def analyze_track(track, music_dir):
    relative_path = track.get("path")

    if not relative_path:
        raise ValueError("Track has no path")

    path = (music_dir / relative_path).resolve()

    if not path.is_relative_to(music_dir):
        raise ValueError("Track path escapes music directory")

    if not path.is_file():
        raise FileNotFoundError(path)

    duration_ms = track.get("duration_ms")

    if duration_ms:
        duration = duration_ms / 1000
    else:
        duration = librosa.get_duration(path=str(path))

    offsets = get_segment_offsets(duration)

    segment_features = []

    for offset in offsets:
        y, sr = librosa.load(
            path,
            sr=SAMPLE_RATE,
            mono=True,
            offset=offset,
            duration=SEGMENT_DURATION,
        )

        features = extract_features(y, sr)
        segment_features.append(features)

    # Усредняем признаки нескольких частей композиции.
    result = np.mean(segment_features, axis=0)

    return {
        "id": track["id"],
        "path": relative_path,
        "title": track.get("title"),
        "artist": track.get("artist"),
        "album": track.get("album"),

        "source": get_file_signature(path),

        "analysis": {
            "sample_rate": SAMPLE_RATE,
            "segment_duration": SEGMENT_DURATION,
            "segments_count": len(segment_features),
            "feature_version": 1,
        },

        "features": {
            name: round(float(value), 6)
            for name, value in zip(FEATURE_NAMES, result)
        },

        # Вектор с фиксированным порядком признаков.
        "vector": [
            round(float(value), 6)
            for value in result
        ],
    }


def main():
    parser = argparse.ArgumentParser(
        description="Extract audio features for Musya"
    )

    parser.add_argument(
        "--library",
        type=Path,
        default=DEFAULT_LIBRARY,
    )

    parser.add_argument(
        "--music-dir",
        type=Path,
        default=DEFAULT_MUSIC_DIR,
    )

    parser.add_argument(
        "--output",
        type=Path,
        default=DEFAULT_OUTPUT,
    )

    parser.add_argument(
        "--limit",
        type=int,
        default=0,
        help="Analyze only first N unprocessed tracks",
    )

    parser.add_argument(
        "--force",
        action="store_true",
        help="Re-analyze all tracks",
    )

    parser.add_argument(
        "--save-every",
        type=int,
        default=10,
    )

    args = parser.parse_args()

    library_path = args.library.expanduser().resolve()
    music_dir = args.music_dir.expanduser().resolve()
    output_path = args.output.expanduser().resolve()

    if not library_path.is_file():
        sys.exit(f"Library not found: {library_path}")

    if not music_dir.is_dir():
        sys.exit(f"Music directory not found: {music_dir}")

    library = load_json(library_path)
    tracks = library.get("tracks", [])

    if output_path.exists() and not args.force:
        existing = load_json(output_path)
        results = {
            item["id"]: item
            for item in existing.get("tracks", [])
        }
    else:
        results = {}

    errors = []

    pending = []

    for track in tracks:
        track_id = track.get("id")

        if not track_id:
            continue

        existing = results.get(track_id)

        if existing and not args.force:
            try:
                path = (music_dir / track["path"]).resolve()

                if existing.get("source") == get_file_signature(path):
                    continue
            except (OSError, KeyError):
                pass

        pending.append(track)

    if args.limit > 0:
        pending = pending[:args.limit]

    print(f"Library tracks: {len(tracks)}")
    print(f"Already analyzed: {len(results)}")
    print(f"To analyze: {len(pending)}")
    print(f"Music directory: {music_dir}")
    print(f"Output: {output_path}")
    print()

    started = time.time()

    for index, track in enumerate(pending, 1):
        title = track.get("title") or track.get("filename")
        artist = track.get("artist") or "Unknown artist"

        print(
            f"[{index}/{len(pending)}] "
            f"{artist} - {title}",
            flush=True,
        )

        try:
            result = analyze_track(track, music_dir)
            results[result["id"]] = result

        except KeyboardInterrupt:
            print("\nInterrupted. Saving progress...")
            break

        except Exception as error:
            print(f"  ERROR: {error}")

            errors.append({
                "id": track.get("id"),
                "path": track.get("path"),
                "error": str(error),
            })

        if index % args.save_every == 0:
            save_json_atomic(
                output_path,
                {
                    "schema_version": 1,
                    "generated_at": datetime.now(
                        timezone.utc
                    ).isoformat(),
                    "model": "librosa",
                    "sample_rate": SAMPLE_RATE,
                    "feature_names": FEATURE_NAMES,
                    "tracks": list(results.values()),
                    "errors": errors,
                },
            )

    save_json_atomic(
        output_path,
        {
            "schema_version": 1,
            "generated_at": datetime.now(
                timezone.utc
            ).isoformat(),
            "model": "librosa",
            "sample_rate": SAMPLE_RATE,
            "feature_names": FEATURE_NAMES,
            "tracks": list(results.values()),
            "errors": errors,
        },
    )

    elapsed = time.time() - started

    print("\nAnalysis finished")
    print(f"Analyzed total: {len(results)}")
    print(f"Errors this run: {len(errors)}")
    print(f"Time: {elapsed / 60:.1f} minutes")
    print(f"Saved to: {output_path}")


if __name__ == "__main__":
    main()

