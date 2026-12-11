from __future__ import annotations

import json
from typing import Any

import cv2
import numpy as np

# Maximum analysis frame dimensions. Portrait and landscape video share the
# same longest-edge limits while preserving each camera's original aspect ratio.
RESOLUTION_LIMITS = {
    "original": None,
    "1080p": (1920, 1080),
    "720p": (1280, 720),
    "480p": (854, 480),
    "360p": (640, 360),
}


def resolution_from_config(raw: Any) -> str:
    """Read a per-session analysis resolution, defaulting safely to original."""
    try:
        config = json.loads(raw) if raw else {}
    except (TypeError, ValueError, UnicodeDecodeError):
        config = {}
    if not isinstance(config, dict):
        return "original"
    value = config.get("analysis_resolution", "original")
    return value if isinstance(value, str) and value in RESOLUTION_LIMITS else "original"


def analysis_dimensions(width: int, height: int, resolution: str) -> tuple[int, int]:
    limit = RESOLUTION_LIMITS.get(resolution)
    if limit is None or width <= 0 or height <= 0:
        return width, height
    max_width, max_height = limit
    if height > width:
        max_width, max_height = max_height, max_width
    scale = min(1.0, max_width / width, max_height / height)
    if scale >= 1.0:
        return width, height
    return max(1, round(width * scale)), max(1, round(height * scale))


def resize_for_analysis(frame: np.ndarray, resolution: str) -> np.ndarray:
    """Fit a frame within a named resolution, preserving aspect ratio and never upscaling."""
    if frame.ndim < 2:
        return frame
    height, width = frame.shape[:2]
    output_size = analysis_dimensions(width, height, resolution)
    if output_size == (width, height):
        return frame
    return cv2.resize(frame, output_size, interpolation=cv2.INTER_AREA)
